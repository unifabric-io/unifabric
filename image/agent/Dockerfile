# syntax=docker/dockerfile:1.7

# bpf compiles the eBPF flow program. It runs on the target platform rather
# than the build platform because the program includes asm/ptrace.h, whose
# struct pt_regs differs per architecture and comes from the native
# linux-libc-dev headers. It is a single small file, so emulation is cheap.
FROM ubuntu:24.04 AS bpf
ARG TARGETARCH
RUN apt-get update && apt-get install -y --no-install-recommends clang libbpf-dev dpkg-dev \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /unifabric
COPY pkg/agent/ebpfflow/bpf/rdma_flow.bpf.c bpf/
# amd64 maps to the x86 BPF target arch, arm64 keeps its name.
RUN BPF_ARCH=$(echo "${TARGETARCH}" | sed 's/^amd64$/x86/') \
    && clang -O2 -g -Wall -Werror -target bpf -D__TARGET_ARCH_${BPF_ARCH} \
       -I/usr/include/$(dpkg-architecture -qDEB_HOST_MULTIARCH) \
       -c bpf/rdma_flow.bpf.c -o /unifabric/rdma_flow.bpf.o

FROM --platform=$BUILDPLATFORM golang:1.26.2 AS builder
ARG TARGETARCH
ARG TARGETOS
WORKDIR /unifabric
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -o /unifabric/agent cmd/agent/main.go
RUN date -u '+%Y-%m-%d %H:%M:%S' > /unifabric/VERSION

# Ubuntu 24.04 ships rdma-core 50, before ibnetdiscover supported split SMI/GSI devices.
FROM ubuntu:24.04 AS rdma
RUN apt-get update && apt-get install -y --no-install-recommends \
        build-essential cmake libnl-3-dev libnl-route-3-dev libudev-dev pkg-config python3 \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
ADD --checksum=sha256:340be509137103677ea30798d6ffe64a991148dae333b79a5bc0744e219fde2f \
    https://github.com/linux-rdma/rdma-core/releases/download/v61.0/rdma-core-61.0.tar.gz /tmp/rdma-core.tar.gz
RUN tar -xzf /tmp/rdma-core.tar.gz --strip-components=1 \
    && cmake -S . -B build -DCMAKE_BUILD_TYPE=Release -DCMAKE_SKIP_RPATH=ON \
        -DCMAKE_INSTALL_SYSCONFDIR=/etc -DNO_MAN_PAGES=1 -DNO_PYVERBS=1 \
    && cmake --build build --target ibnetdiscover --parallel 4

FROM ubuntu:24.04
RUN apt-get update && apt-get install -y lldpd iproute2 \
    && rm -rf /var/lib/apt/lists/*
COPY --from=rdma /src/build/bin/ibnetdiscover /usr/sbin/ibnetdiscover
# Copy only the versioned files; ldconfig creates the SONAME symlinks.
COPY --from=rdma /src/build/lib/libibmad.so.*.* /src/build/lib/libibumad.so.*.* \
    /src/build/lib/libibnetdisc.so.*.* /usr/local/lib/
RUN ldconfig && ibnetdiscover -V 2>&1 | grep -F 'BUILD VERSION: 61.0'
WORKDIR /unifabric
COPY --from=builder /unifabric/agent /usr/bin/unifabric/agent
COPY --from=builder /unifabric/VERSION VERSION
COPY --from=bpf /unifabric/rdma_flow.bpf.o /usr/lib/unifabric/rdma_flow.bpf.o
COPY --chmod=755 image/agent/entrypoint.sh /usr/bin/unifabric/entrypoint.sh
