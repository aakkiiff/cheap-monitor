FROM golang:1.25-alpine AS builder

RUN apk add --no-cache gcc musl-dev
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY main.go config.go retry.go discord.go checks.go docker.go logs.go stats.go ./
COPY ui/ ./ui/
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /chowkidar .

FROM alpine:3.21

RUN apk add --no-cache ca-certificates
COPY --from=builder /chowkidar /chowkidar
RUN mkdir -p /data/stats
EXPOSE 8080

CMD ["/chowkidar"]
