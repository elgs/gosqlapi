# syntax=docker/dockerfile:1

FROM golang:1.27-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/gosqlapi ./cmd/gosqlapi

FROM alpine:3.21
RUN apk add --no-cache ca-certificates && adduser -D -H -u 10001 gosqlapi

WORKDIR /app
COPY --from=builder /out/gosqlapi /usr/local/bin/gosqlapi

USER gosqlapi
EXPOSE 8080
ENTRYPOINT ["gosqlapi"]
