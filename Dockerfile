# Build stage
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/guardproxy ./cmd/guardproxy \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/demoapp ./cmd/demoapp

# Runtime stage: static binaries on a minimal base, running as non-root
FROM gcr.io/distroless/static-debian12:nonroot AS proxy
COPY --from=build /out/guardproxy /guardproxy
COPY rules.example.json /etc/guardproxy/rules.json
EXPOSE 8080 9090
ENTRYPOINT ["/guardproxy", "-listen", ":8080", "-admin", ":9090", "-rules", "/etc/guardproxy/rules.json"]

FROM gcr.io/distroless/static-debian12:nonroot AS demoapp
COPY --from=build /out/demoapp /demoapp
EXPOSE 9000
ENTRYPOINT ["/demoapp", "-listen", ":9000"]
