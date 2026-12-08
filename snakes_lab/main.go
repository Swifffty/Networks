package main

import (
	"context"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"snakes_lab/network"
)

//go:embed ui/*
var assets embed.FS

func resolveCourse(ctx context.Context, out chan<- netip.AddrPort) {
	defer close(out)
	r := &net.Resolver{PreferGo: true}
	for {
		lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
		ips, err := r.LookupNetIP(lookup, "ip4", network.CourseHost)
		cancel()
		if err == nil {
			for _, ip := range ips {
				if ip.Is4() {
					select {
					case out <- netip.AddrPortFrom(ip, network.CoursePort):
					case <-ctx.Done():
						return
					}
					break
				}
			}
		}
		delay := 5 * time.Second
		if err == nil {
			delay = 60 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
func main() {
	runtime.GOMAXPROCS(2)

	debug.SetMaxThreads(64)
	noBrowser := flag.Bool("no-browser", false, "do not open the browser automatically")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	dns := make(chan netip.AddrPort, 1)
	go resolveCourse(ctx, dns)
	e, err := network.New(dns)
	if err != nil {
		log.Fatal(err)
	}
	defer e.Close()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	url := "http://" + listener.Addr().String()
	host := listener.Addr().String()
	static, _ := fs.Sub(assets, "ui")
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.FS(static)))
	mux.HandleFunc("/api/view", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			w.WriteHeader(405)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(e.JSON())
	})
	mux.HandleFunc("/api/action", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Origin") != url || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "Invalid request", 403)
			return
		}
		var a network.Action
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
		d.DisallowUnknownFields()
		if err := d.Decode(&a); err != nil {
			http.Error(w, "Invalid action", 400)
			return
		}
		if err := d.Decode(new(any)); err != io.EOF {
			http.Error(w, "Invalid action", 400)
			return
		}
		if !e.Submit(a) {
			http.Error(w, "Queue busy", 429)
			return
		}
		w.WriteHeader(204)
	})


	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host {
			http.Error(w, "Invalid host", 403)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'")
		mux.ServeHTTP(w, r)
	}), ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	limited := &limitListener{Listener: listener, slots: make(chan struct{}, 8), done: make(chan struct{})}
	go func() {
		if err := server.Serve(limited); err != nil && err != http.ErrServerClosed {
			log.Print(err)
			cancel()
		}
	}()
	fmt.Printf("Змейка по сети: %s\nCtrl+C — завершить приложение\n", url)
	if !*noBrowser {
		cmd := exec.Command("xdg-open", url)
		if err := cmd.Start(); err == nil {
			go cmd.Wait()
		}
	}
	<-ctx.Done()
	e.Submit(network.Action{Kind: "leave"})
	time.Sleep(1100 * time.Millisecond)
	_ = server.Close()
}

type limitListener struct {
	net.Listener
	slots chan struct{}
	done  chan struct{}
	once  sync.Once
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitConn{Conn: c, release: func() { <-l.slots }}, nil
}
func (l *limitListener) Close() error { l.once.Do(func() { close(l.done) }); return l.Listener.Close() }

type limitConn struct {
	net.Conn
	release func()
	once    sync.Once
}

func (c *limitConn) Close() error { err := c.Conn.Close(); c.once.Do(c.release); return err }
