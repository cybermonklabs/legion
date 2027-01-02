package main

import (
	"context"
	"errors"
	"flag"
	"net/http"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const cipherdTestParallelism = 4

const (
	fakeHeldPersonEnv        = "CIPHERD_TEST_FAKE_HELD_PERSON"
	fakeUncheckablePersonEnv = "CIPHERD_TEST_FAKE_UNCHECKABLE_PERSON"
)

var (
	brokerTransport = http.DefaultTransport.(*http.Transport).Clone()
	brokerHTTP      = &http.Client{Transport: brokerTransport}
)

var runCases = testwait.Run

func TestMain(m *testing.M) {
	if heldPerson, ok := os.LookupEnv(fakeHeldPersonEnv); ok {
		uncheckablePerson := os.Getenv(fakeUncheckablePersonEnv)
		gate := hold.New(func(_ context.Context, login string) hold.Verdict {
			switch {
			case heldPerson != "" && login == heldPerson:
				return hold.Verdict{Kind: hold.Held}
			case uncheckablePerson != "" && login == uncheckablePerson:
				return hold.Verdict{Kind: hold.Uncheckable, Err: errors.New("the fake hold source cannot check this person")}
			default:
				return hold.Verdict{Kind: hold.Served}
			}
		})
		serveBroker(gate)
		os.Exit(0)
	}
	if err := flag.Set("test.parallel", strconv.Itoa(cipherdTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	code := cmdtest.Run(func() int { return runCases(m) })
	brokerTransport.CloseIdleConnections()
	os.Exit(code)
}

func startBrokerWithFakeHold(t *testing.T, env []string, heldPerson, uncheckablePerson string) *brokerProcess {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("find the compiled broker test executable: %v", err)
	}
	return startBroker(t, brokerOptions{
		Binary: binary,
		Env: append(slices.Clone(env),
			fakeHeldPersonEnv+"="+heldPerson,
			fakeUncheckablePersonEnv+"="+uncheckablePerson),
	})
}

func callContext(t testing.TB) (context.Context, context.CancelFunc) {
	t.Helper()
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return context.WithDeadline(t.Context(), end)
	}
	return t.Context(), func() {}
}
