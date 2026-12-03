FROM golang:1.26 AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go vet ./... && go test ./... \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /fastcollector ./cmd/agent

FROM alpine:3.20
COPY --from=builder /fastcollector /usr/local/bin/fastcollector
CMD ["fastcollector"]
