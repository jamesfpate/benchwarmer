# benchwarmer: the binary plus the docker CLI, which drives the host's Docker through its mounted socket.
FROM golang:1.27.4 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /benchwarmer .

FROM docker:29.10.1-cli
COPY --from=build /benchwarmer /usr/local/bin/benchwarmer
ENTRYPOINT ["benchwarmer"]
CMD ["-config", "/etc/benchwarmer/benchwarmer.yaml"]
