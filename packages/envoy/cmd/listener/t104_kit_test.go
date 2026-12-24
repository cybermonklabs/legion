package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const t104CloseHold = 15 * time.Second

const t104TradeHold = 31 * time.Second

var t104RemovedClosed, t104TradeHeld atomic.Bool

func init() {
	if os.Getenv("T104_PLACE") == "slow-trade" {
		http.DefaultTransport = t104SlowTrade{next: http.DefaultTransport}
	}
}

type t104SlowTrade struct{ next http.RoundTripper }

func (s t104SlowTrade) RoundTrip(req *http.Request) (*http.Response, error) {
	hold := false
	if req.URL.Path == "/v1/oauth/token" && req.Body != nil && t104RemovedClosed.Load() {
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		form, _ := url.ParseQuery(string(body))
		hold = form.Get("session") == "ses_live_removed" && form.Get("grant_type") == "urn:ietf:params:oauth:grant-type:token-exchange" && t104TradeHeld.CompareAndSwap(false, true)
	}
	resp, err := s.next.RoundTrip(req)
	if !hold || err != nil {
		return resp, err
	}
	fmt.Fprintf(os.Stderr, "t104: holding the token route's answer to ses_live_removed's reopen trade for %s\n", t104TradeHold)
	select {
	case <-time.After(t104TradeHold):
		fmt.Fprintf(os.Stderr, "t104: handed on the token route's answer to ses_live_removed's reopen trade\n")
		return resp, nil
	case <-req.Context().Done():
		_ = resp.Body.Close()
		fmt.Fprintf(os.Stderr, "t104: the client stopped waiting for the held answer: %v\n", context.Cause(req.Context()))
		return nil, req.Context().Err()
	}
}

var t104Sessions sync.Map

// t104Owned puts the slow-trade hold on the live session's own transport, which the rig gives each
// session in place of http.DefaultTransport.
func t104Owned(next *http.Transport) http.RoundTripper {
	if os.Getenv("T104_PLACE") == "slow-trade" {
		return t104SlowTrade{next: next}
	}
	return next
}

func t104Tag(client *relaySocketClient, session string) *relaySocketClient {
	t104Sessions.Store(client.conn, session)
	return client
}

func t104Closed(client *relaySocketClient) chan<- error {
	session, _ := t104Sessions.Load(client.conn)
	if session == "ses_live_removed" {
		t104RemovedClosed.Store(true)
	}
	place := os.Getenv("T104_PLACE")
	if !(place == "removed-close" && session == "ses_live_removed" || place == "kept-close" && session == "ses_live_kept") {
		return client.closed
	}
	held := make(chan error, 1)
	go func() {
		err := <-held
		fmt.Fprintf(os.Stderr, "t104: holding the close of %v for %s: %v\n", session, t104CloseHold, err)
		time.Sleep(t104CloseHold)
		select {
		case client.closed <- err:
			fmt.Fprintf(os.Stderr, "t104: handed on the close of %v\n", session)
		default:
		}
	}()
	return held
}
