package store

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type cancelPacketProxy struct {
	listener    net.Listener
	cancels     chan uint32
	acceptDone  chan struct{}
	connections sync.WaitGroup
}

// postgresCancelPacketProxy forwards real PostgreSQL connections and records only cancel packets.
func postgresCancelPacketProxy(t *testing.T, upstream string) *cancelPacketProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &cancelPacketProxy{listener: listener, cancels: make(chan uint32, 8), acceptDone: make(chan struct{})}
	go func() {
		defer close(p.acceptDone)
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			p.connections.Add(1)
			go func() {
				defer p.connections.Done()
				defer func() { _ = client.Close() }()
				server, err := net.DialTimeout("tcp", upstream, 5*time.Second)
				if err != nil {
					return
				}
				defer func() { _ = server.Close() }()
				var header [4]byte
				if _, err := io.ReadFull(client, header[:]); err != nil {
					return
				}
				size := binary.BigEndian.Uint32(header[:])
				if size < 8 || size > 10000 {
					return
				}
				packet := make([]byte, size)
				copy(packet, header[:])
				if _, err := io.ReadFull(client, packet[4:]); err != nil {
					return
				}
				if n, err := server.Write(packet); err != nil || n != len(packet) {
					return
				}
				if size == 16 && binary.BigEndian.Uint32(packet[4:8]) == 80877102 {
					p.cancels <- binary.BigEndian.Uint32(packet[8:12])
					return
				}
				go func() { _, _ = io.Copy(server, client); _ = server.(*net.TCPConn).CloseWrite() }()
				_, _ = io.Copy(client, server)
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-p.acceptDone
		testwait.Returns(t, "every proxied connection's goroutine to end", p.connections.Wait)
	})
	return p
}

func TestMigrationTimeoutSendsPostgresCancelRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := emptyDatabase(t)
	direct, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(direct.Close)
	if _, err := direct.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("test database URL is invalid")
	}
	upstream := net.JoinHostPort(config.ConnConfig.Host, strconv.Itoa(int(config.ConnConfig.Port)))
	proxy := postgresCancelPacketProxy(t, upstream)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("test database URL is invalid")
	}
	u.Host = proxy.listener.Addr().String()
	q := u.Query()
	q.Set("sslmode", "disable")
	u.RawQuery = q.Encode()
	st, err := Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	conn, unmark, err := st.Pool().acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	controlPID := conn.Conn().PgConn().PID()
	controlCtx, controlCancel := context.WithTimeout(ctx, 5*time.Second)
	err = conn.Conn().PgConn().CancelRequest(controlCtx)
	controlCancel()
	_ = conn.Conn().Close(ctx)
	conn.Release()
	unmark()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-proxy.cancels:
		if got != controlPID {
			t.Fatalf("control cancel targeted pid %d, want %d", got, controlPID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("proxy did not observe the control cancel request")
	}
	const query = `select pg_sleep(60) /* migration cancel packet fixture */`
	migrationCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := st.migrate(migrationCtx, []migrations.Migration{{Version: 99999999999998, Name: "cancel-wire-fixture", SQL: query}})
		done <- err
	}()
	var pid int
	testwait.Eventually(t, "migration query running on PostgreSQL", func() bool {
		return direct.Pool().QueryRow(ctx, `select pid from pg_stat_activity where datname=current_database() and query=$1 and state='active'`, query).Scan(&pid) == nil
	})
	defer func() { _, _ = direct.Pool().Exec(ctx, `select pg_cancel_backend($1)`, pid) }()
	select {
	case <-proxy.cancels:
		t.Fatal("migration sent a cancel request before its deadline")
	default:
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timed-out migration error = %v, want deadline exceeded", err)
		}
	case <-testwait.Context(t).Done():
		t.Fatal("timed-out migration did not return")
	}
	select {
	case got := <-proxy.cancels:
		if got != uint32(pid) {
			t.Fatalf("migration timeout canceled pid %d, want %d", got, pid)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("migration timeout sent no PostgreSQL cancel request")
	}
}
