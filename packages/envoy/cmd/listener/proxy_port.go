package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/pires/go-proxyproto"
	"github.com/sjawhar/envoy/internal/logging"
)

// listenProxyHTTP binds the optional PROXY port to the primary socket's address and IP scope.
func listenProxyHTTP(primary *net.TCPListener, port string, logger *logging.Logger) (net.Listener, error) {
	value, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, errors.New("ENVOY_PROXY_PORT must be an integer from 0 to 65535")
	}
	addr := *primary.Addr().(*net.TCPAddr)
	addr.Port = int(value)
	network := "tcp"
	if addr.IP.To4() != nil {
		network = "tcp4"
	} else {
		v6Only, err := proxyPrimaryIPv6Only(primary)
		if err != nil {
			return nil, err
		}
		if v6Only {
			network = "tcp6"
		}
	}
	ln, err := net.ListenTCP(network, &addr)
	if err != nil {
		return nil, fmt.Errorf("bind ENVOY_PROXY_PORT: %w", err)
	}
	return &proxyHTTPListener{TCPListener: ln, logger: logger}, nil
}

// Both an IPv6-only wildcard and a dual-stack wildcard report [::]. Read the socket option.
func proxyPrimaryIPv6Only(primary *net.TCPListener) (bool, error) {
	raw, err := primary.SyscallConn()
	if err != nil {
		return false, fmt.Errorf("inspect primary listener for ENVOY_PROXY_PORT: %w", err)
	}
	var v6Only int
	if controlErr := raw.Control(func(fd uintptr) {
		v6Only, err = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_V6ONLY)
	}); controlErr != nil {
		return false, fmt.Errorf("inspect primary listener for ENVOY_PROXY_PORT: %w", controlErr)
	}
	if err != nil {
		return false, fmt.Errorf("read IPV6_V6ONLY for ENVOY_PROXY_PORT: %w", err)
	}
	return v6Only != 0, nil
}

// proxyHeaderTimeout is how long a connection to the proxy port has to send its PROXY header: 10 s,
// or the wait storeRequestWaitBuild gives in a test build that set it (storeRequestWaitOr), so a
// listener process a row starts does not close a connection the row holds half-open while a loaded
// machine serves another. No deployment sets that build value.
const proxyHeaderTimeout = 10 * time.Second

// Only the trusted proxy may reach this listener. Accept wraps the socket without reading it.
type proxyHTTPListener struct {
	*net.TCPListener
	logger *logging.Logger
}

func (l *proxyHTTPListener) Accept() (net.Conn, error) {
	conn, err := l.AcceptTCP()
	if err != nil {
		return nil, err
	}
	return &proxyHTTPConn{
		Conn: proxyproto.NewConn(conn, proxyproto.WithPolicy(proxyproto.REQUIRE),
			proxyproto.ValidateHeader(requireProxyTCPPeer), proxyproto.SetReadHeaderTimeout(storeRequestWaitOr(proxyHeaderTimeout))),
		logger: l.logger,
	}, nil
}

func requireProxyTCPPeer(header *proxyproto.Header) error {
	peer, _, tcp := header.TCPAddrs()
	if header.Command != proxyproto.PROXY || !tcp || peer == nil || peer.IP.IsUnspecified() {
		return errors.New("PROXY header has no TCP source address")
	}
	return nil
}

type proxyHTTPConn struct {
	*proxyproto.Conn
	logger *logging.Logger
	reject sync.Once
}

// net/http calls RemoteAddr in the connection goroutine, not in the Accept loop. Parse there so
// a slow header cannot delay another connection. Read and Write return the parser's cached
// rejection instead of passing data between the socket and HTTP. Closing the socket ends the
// connection immediately.
func (c *proxyHTTPConn) RemoteAddr() net.Addr {
	if header := c.ProxyHeader(); header != nil {
		return header.SourceAddr
	}
	raw := c.Raw()
	peer := raw.RemoteAddr()
	c.reject.Do(func() {
		c.logger.Warn("listener PROXY connection rejected",
			slog.String("peer", peer.String()),
			slog.String("reason", "invalid_or_missing_header"))
		_ = raw.Close()
	})
	return peer
}

func (c *proxyHTTPConn) LocalAddr() net.Addr { return c.Raw().LocalAddr() }

// CloseWrite lets net/http send a FIN before closing a connection with unread request bytes.
func (c *proxyHTTPConn) CloseWrite() error { return c.Raw().(*net.TCPConn).CloseWrite() }
