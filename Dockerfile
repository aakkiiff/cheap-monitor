FROM golang:1.25-alpine AS builder

RUN apk add --no-cache gcc musl-dev
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY main.go .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /chowkidar main.go

FROM alpine:3.21

RUN apk add --no-cache ca-certificates
COPY --from=builder /chowkidar /chowkidar

CMD ["/chowkidar"]
