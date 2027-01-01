package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/atefake"
	"github.com/sjawhar/legion/atefake/internal/fork/preview"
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

	create, get := ateapi.Control_CreateActor_FullMethodName, ateapi.Control_GetActor_FullMethodName
	const refused = "--preview applies to create only"
	for _, step := range []struct {
		args []string
		err  string
		want []received
	}{
		{args: []string{"create", "--actor", "a", "--preview"}, want: []received{{create, []string{"true"}}}},
		{args: []string{"create", "--actor", "b"}, want: []received{{create, nil}}},
		{args: []string{"get", "--actor", "a", "--preview"}, err: refused},
		{args: []string{"resume", "--actor", "a", "--preview"}, err: refused},
		{args: []string{"delete", "--actor", "b", "--preview"}, err: refused},
		{args: []string{"get", "--actor", "a"}, want: []received{{get, nil}}},
	} {
		mu.Lock()
		calls = nil
		mu.Unlock()
		var out, errOut bytes.Buffer
		err := run(t.Context(), append([]string{"ctl", step.args[0], "--addr", l.Addr().String()}, step.args[1:]...), &out, &errOut)
		if got := fmt.Sprint(err); step.err != "" && got != step.err || step.err == "" && err != nil {
			t.Errorf("ctl %v answered %v, want %q", step.args, err, step.err)
		}
		mu.Lock()
		got := slices.Clone(calls)
		mu.Unlock()
		if !slices.EqualFunc(got, step.want, func(a, b received) bool {
			return a.method == b.method && slices.Equal(a.header, b.header)
		}) {
			t.Errorf("ctl %v sent %v, want %v", step.args, got, step.want)
		}
	}
}
