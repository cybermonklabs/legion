package main

import (
	"context"
	"github.com/sjawhar/envoy/internal/sessionmail"
	"io"
)

type connection struct{ servers, tokenFile string }
type connectService func(context.Context, connection) (sessionmail.Service, func(), error)

func run(context.Context, []string, connectService, io.Writer, io.Writer) int { return 99 }
func connect(context.Context, connection) (sessionmail.Service, func(), error) {
	return nil, func() {}, nil
}
func main() {}
