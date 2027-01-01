FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/vibecord-server .

FROM alpine:3.20
RUN apk add --no-cache ca-certificates
COPY --from=build /out/vibecord-server /usr/local/bin/vibecord-server
WORKDIR /data
VOLUME ["/data"]
EXPOSE 8080
# Нужны переменные: DL_DB (DSN постгреса), DL_MEDIA (каталог загрузок), DL_SECRET (общий секрет)
ENTRYPOINT ["vibecord-server"]
CMD ["-addr", ":8080"]
