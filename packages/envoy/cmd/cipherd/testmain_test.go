package main

import (
	"context"
	"flag"
	"net/http"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const cipherdTestParallelism = 4

var (
	brokerTransport = http.DefaultTransport.(*http.Transport).Clone()
	brokerHTTP      = &http.Client{Transport: brokerTransport}
)

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(cipherdTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	secrets.DefaultDeadlineForTest(testwait.MainGiveUpAt)
	code := cmdtest.Main(m)
	brokerTransport.CloseIdleConnections()
	os.Exit(code)
}

func callContext(t testing.TB) (context.Context, context.CancelFunc) {
	t.Helper()
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return context.WithDeadline(t.Context(), end)
	}
	return t.Context(), func() {}
}
