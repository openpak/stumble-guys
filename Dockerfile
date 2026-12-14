# syntax=docker/dockerfile:1
# Stumble Guys' backend (api/matchmaking/localization.stumbleguys.com) for the Switch build.
# Plain HTTP on 23550 behind the TLS terminator; health on 23552.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine@sha256:d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOWORK=off go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/stumbled ./cmd/stumbled

FROM gcr.io/distroless/static@sha256:4c2cd1dee442c9a99924a378c7c126fac8fef14771579ef567c3f2bdd7a5122a
COPY --from=build /out/stumbled /stumbled
USER nonroot:nonroot
EXPOSE 23550 23552
ENTRYPOINT ["/stumbled", "-data", "/data"]
