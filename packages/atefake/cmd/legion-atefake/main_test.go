package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/atefake"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/preview"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type received struct {
	method string
	header []string
}

func TestCtlSendsThePreviewHeaderWithCreateOnly(t *testing.T) {
	t.Parallel()
	cfg, err := loadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.StateDir = t.TempDir()
	s, err := atefake.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	var mu sync.Mutex
	var calls []received
	g := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		mu.Lock()
		calls = append(calls, received{info.FullMethod, md.Get(preview.Header)})
		mu.Unlock()
		return handler(ctx, req)
	}))
	s.Register(g)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = g.Serve(l) }()
	t.Cleanup(g.Stop)

	send := func(args ...string) ([]received, error) {
		mu.Lock()
		calls = nil
		mu.Unlock()
		var out, errOut bytes.Buffer
		err := run(t.Context(), append([]string{"ctl", args[0], "--addr", l.Addr().String()}, args[1:]...), &out, &errOut)
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls), err
	}
	create := ateapi.Control_CreateActor_FullMethodName
	for _, optIn := range []bool{true, false} {
		args := []string{"create", "--actor", fmt.Sprintf("preview-%t", optIn)}
		if optIn {
			args = append(args, "--preview")
		}
		got, err := send(args...)
		if err != nil {
			t.Errorf("ctl %v: %v", args, err)
		}
		if !slices.ContainsFunc(got, func(call received) bool { return call.method == create }) {
			t.Errorf("ctl %v sent %v, with no %s", args, got, create)
		}
		for _, call := range got {
			want := []string(nil)
			if optIn && call.method == create {
				want = []string{"true"}
			}
			if !slices.Equal(call.header, want) {
				t.Errorf("ctl %v sent %s with %s %q, want %q", args, call.method, preview.Header, call.header, want)
			}
		}
	}
	for _, op := range ctlOps {
		if op == "create" {
			continue
		}
		args := []string{op, "--actor", "preview-true", "--preview"}
		if got, err := send(args...); !errors.Is(err, errPreviewNotCreate) || len(got) != 0 {
			t.Errorf("ctl %v answered %v and sent %v, want %q and no call", args, err, got, errPreviewNotCreate)
		}
	}
}
