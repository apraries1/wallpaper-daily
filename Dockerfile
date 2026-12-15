FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS build
WORKDIR /src
COPY go.mod *.go ./
COPY web ./web
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/wallpaper . \
 && mkdir -p /layout/images /layout/data/uploads

FROM scratch
COPY --from=build --chown=10001:10001 /layout/ /
COPY --from=build /out/wallpaper /wallpaper
ENV IMAGE_DIR=/images DATA_DIR=/data TZ=Asia/Shanghai
USER 10001:10001
VOLUME ["/data"]
EXPOSE 8080
ENTRYPOINT ["/wallpaper"]
