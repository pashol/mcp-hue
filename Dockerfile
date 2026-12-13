FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine AS build
WORKDIR /src
ADD --checksum=sha256:dd104a578b98e7e637e14e1d49acfa1e6843caf36753d39c2a00f2cdda0374fc https://codeload.github.com/Marceltov/sesamcp/tar.gz/4cac5846b56541e2d9a8f879582f64393249e2b4 /source.tar.gz
RUN tar xzf /source.tar.gz --strip-components=1
WORKDIR /src/go
RUN go mod download
COPY hue_request.go hue_response.go internal/openapi/
RUN sed -i '/^func appClient()/,/^}/s/t.DisableCompression = false/configureHueTLS(t)/' internal/service/service.go \
    && sed -i '/^func appClient()/,/^}/s/Transport: t,/Transport: newAnimationTransport(t),/' internal/service/service.go \
    && grep -q 'Transport: newAnimationTransport(t)' internal/service/service.go \
    && grep -q 'configureHueTLS(t)' internal/service/service.go \
    && sed -i '/^func ToResult(r \*Read, tool string)/a\    if failure := hueFailure(r); failure != nil { return failure, nil }' internal/openapi/answer.go \
    && grep -q 'failure := hueFailure' internal/openapi/answer.go \
    && sed -i '/^func Build(op /,/^}/s/return out, nil/return validateHueRequest(op, args, out)/' internal/openapi/request.go \
    && grep -q 'return validateHueRequest' internal/openapi/request.go

FROM build AS test
RUN apk add --no-cache gcc musl-dev
COPY hue_tls.go hue_events.go hue_targets.go hue_animation*.go internal/service/
RUN --mount=type=cache,target=/root/.cache/go-build go test -race ./internal/service -run TestHueAnimation -v

FROM build AS compile
COPY hue_tls.go hue_events.go hue_targets.go hue_animation.go internal/service/
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
       -ldflags="-s -w -X github.com/marceltov/sesamcp/go/internal/service.Version=0.7.0-hue2" \
       -o /sesamcp ./cmd/sesamcp

FROM ghcr.io/marceltov/sesamcp:0.7.0@sha256:d4ba01b564ea60bfe1945df48fa242ccb1a63bfb6018bf2012f9d3283a6b1e08
LABEL org.opencontainers.image.source="https://github.com/pashol/mcp-hue" \
      org.opencontainers.image.title="mcp-hue" \
      org.opencontainers.image.description="Philips Hue MCP server with OAuth and local effects" \
      org.opencontainers.image.licenses="AGPL-3.0-only"
COPY LICENSE /LICENSE
COPY --from=compile /sesamcp /usr/local/bin/sesamcp
