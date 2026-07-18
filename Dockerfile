# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build \
    -trimpath -ldflags="-s -w" -o /out/apitrust ./cmd/apitrust

FROM alpine:3.22
RUN addgroup -S -g 10001 apitrust \
    && adduser -S -D -H -u 10001 -G apitrust apitrust \
    && mkdir -p /etc/apitrust /var/lib/apitrust \
    && chown -R apitrust:apitrust /var/lib/apitrust

COPY --from=build /out/apitrust /usr/local/bin/apitrust

USER apitrust:apitrust
EXPOSE 8080
VOLUME ["/var/lib/apitrust"]
ENTRYPOINT ["/usr/local/bin/apitrust"]
CMD ["-config", "/etc/apitrust/config.yaml"]
