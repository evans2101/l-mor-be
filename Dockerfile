FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /lmor-api ./cmd/api

FROM alpine:3.22
RUN adduser -D -H -u 10001 lmor
COPY --from=build /lmor-api /usr/local/bin/lmor-api
USER 10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/lmor-api"]
