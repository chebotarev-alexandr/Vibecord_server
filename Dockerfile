FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/discord-lite-server .

FROM alpine:3.20
RUN apk add --no-cache ca-certificates
COPY --from=build /out/discord-lite-server /usr/local/bin/discord-lite-server
WORKDIR /data
VOLUME ["/data"]
EXPOSE 8080
ENTRYPOINT ["discord-lite-server"]
CMD ["-addr", ":8080", "-data", "/data/data.json"]
