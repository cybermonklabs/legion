package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// startMovedAloneMainsAuth stands in for main's auth service, whose listener answer is
// natsgrant.Listener, not this release's ListenerAnswer. It admits only token as the password of
// user service. Its subscription reaches the hub before it returns. The answering goroutine
// reports through done, which cleanup joins before reporting to t: a server can finish a client's
// connect before the answer handler returns, and nats.go's Close does not wait for that handler.
func startMovedAloneMainsAuth(t *testing.T, url string, keys testnats.CalloutKeys, token string, expires time.Time) {
	t.Helper()
	issuer, err := nkeys.FromSeed([]byte(keys.IssuerSeed))
	if err != nil {
		t.Fatalf("read main's auth stand-in's issuer key: %v", err)
	}
	curve, err := nkeys.FromSeed([]byte(keys.XKeySeed))
	if err != nil {
		t.Fatalf("read main's auth stand-in's curve key: %v", err)
	}
	conn, err := testnats.AwaitConnectSeed(t, url, keys.ServiceSeed)
	if err != nil {
		t.Fatalf("connect main's auth stand-in as the service user: %v", err)
	}
	subscription, err := conn.SubscribeSync("$SYS.REQ.USER.AUTH")
	if err != nil {
		conn.Close()
		t.Fatalf("subscribe main's auth stand-in: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		for {
			request, err := subscription.NextMsgWithContext(ctx)
			if err != nil {
				if ctx.Err() != nil {
					err = nil
				}
				done <- err
				return
			}
			if err := answerMovedAloneMainsAuth(request, issuer, curve, token, expires); err != nil {
				done <- err
				return
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		conn.Close()
		if err := <-done; err != nil {
			t.Errorf("main's auth stand-in: %v", err)
		}
	})
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("main's auth stand-in's subscription to reach the hub: %v", err)
	}
}

// answerMovedAloneMainsAuth opens and decodes the hub's sealed request, signs either main's
// listener grant or a refusal, and seals its answer to the hub's curve key. Like natscallout.admit,
// it names $G as the user's audience and encodes every allow and deny and the token's expiry.
func answerMovedAloneMainsAuth(message *natsgo.Msg, issuer, curve nkeys.KeyPair, token string, expires time.Time) error {
	request, err := curve.Open(message.Data, message.Header.Get("Nats-Server-Xkey"))
	if err != nil {
		return fmt.Errorf("open the sealed authorization request: %w", err)
	}
	claims, err := jwt.DecodeAuthorizationRequestClaims(string(request))
	if err != nil {
		return fmt.Errorf("decode the authorization request: %w", err)
	}
	response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
	response.Audience = claims.Server.ID
	if claims.ConnectOptions.Username == "service" && claims.ConnectOptions.Password == token {
		grant := natsgrant.Listener(privateRigMachine)
		user := jwt.NewUserClaims(claims.UserNkey)
		user.Audience = "$G"
		user.Expires = expires.Unix()
		user.Pub.Allow.Add(grant.Publish...)
		user.Sub.Allow.Add(grant.Subscribe...)
		user.Pub.Deny.Add(grant.PublishDeny...)
		user.Sub.Deny.Add(grant.SubscribeDeny...)
		if response.Jwt, err = user.Encode(issuer); err != nil {
			return fmt.Errorf("sign the listener's user JWT: %w", err)
		}
	} else {
		response.Error = "not the listener's service token"
	}
	answer, err := response.Encode(issuer)
	if err != nil {
		return fmt.Errorf("sign the authorization response: %w", err)
	}
	sealed, err := curve.Seal([]byte(answer), claims.Server.XKey)
	if err != nil {
		return fmt.Errorf("seal the authorization response: %w", err)
	}
	if err := message.Respond(sealed); err != nil {
		return fmt.Errorf("answer the authorization request: %w", err)
	}
	return nil
}
