## Запуск

    cd Networks/SOCKS5_lab
    go run . <port> [dns_ipv4:port]

Примеры:

    go run . 1080                  # DNS-резолвер берётся из /etc/resolv.conf
    go run . 1080 8.8.8.8:53       # свой DNS-резолвер

## Сборка

    go build -o socks5 .
    ./socks5 1080

## Проверка UDP ASSOCIATE

    python3 tests/udp_test.py 1080          # UDP-эхо на localhost через прокси
    python3 tests/udp_test.py 1080 --dns    # + DNS-запрос к доменному имени (нужен интернет)
