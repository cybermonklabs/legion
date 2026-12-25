//go:build natslive && unix

package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nats-io/jwt/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// calloutQueue is the queue group of the callout's responders, one on each member, so a member's
// request is answered once.
const calloutQueue = "catchuprig-callout"

// calloutSettings name the environment entries that carry the seeds of the callout's keys, which
// the plan drew (callout in plan.go): the service user the responders connect as, and the issuer
// account that signs each user it admits.
const (
	calloutServiceSeedSetting = "CATCHUPRIG_CALLOUT_SERVICE_SEED"
	calloutIssuerSeedSetting  = "CATCHUPRIG_CALLOUT_ISSUER_SEED"
)

// callout answers the cluster's authorization requests as the auth callout of a catch-up cluster
// does (testnats.CatchupCallout in its default mode): it admits a CONNECT as
// natscred.CatchupStoreUser or natscred.CatchupAnswerUser whose password is the token, into
// testnats.CatchupStoreAccount with the grant Cipher gives that kind (natsgrant.CatchupStore, and
// natsgrant.CatchupAnswer of the service's identity), and refuses every other request. A storage
// user expires with the token; an answering user at the earlier of the token's expiry and its
// request's iat plus contracts.CatchupSendingLife, since the service takes a sending connection only
// from a user that expires within that life. The cluster's every static user is in the callout's
// auth_users, so no member asks about one.
type callout struct {
	issuer      nkeys.KeyPair
	token       string
	tokenExpiry time.Time
	store       testnats.Grant
	answering   testnats.Grant
	conns       []*natsgo.Conn
}

// signedGrant is p as the callout signs it into a user claim.
func signedGrant(p natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: p.Publish, Deny: p.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: p.Subscribe, Deny: p.SubscribeDeny},
	}
}

// startCallout reads the seeds environ carries and the token at tokenFile, and starts a responder
// on each of urls as the service user, each in one queue group, admitting the answering kind of
// identity; close ends them.
func startCallout(environ []string, urls []string, tokenFile, identity string) (*callout, error) {
	lookup := func(name string) string {
		value := ""
		for _, entry := range environ {
			if found, ok := strings.CutPrefix(entry, name+"="); ok {
				value = found
			}
		}
		return value
	}
	serviceSeed, issuerSeed := lookup(calloutServiceSeedSetting), lookup(calloutIssuerSeedSetting)
	if serviceSeed == "" || issuerSeed == "" {
		return nil, fmt.Errorf("%s and %s are required", calloutServiceSeedSetting, calloutIssuerSeedSetting)
	}
	issuer, err := nkeys.FromSeed([]byte(issuerSeed))
	if err != nil {
		return nil, fmt.Errorf("read the issuer seed: %w", err)
	}
	service, err := nkeys.FromSeed([]byte(serviceSeed))
	if err != nil {
		return nil, fmt.Errorf("read the service seed: %w", err)
	}
	servicePublic, err := service.PublicKey()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, fmt.Errorf("read the token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	expiry, err := tokenExpiry(token)
	if err != nil {
		return nil, err
	}
	answering, err := natsgrant.CatchupAnswer(identity)
	if err != nil {
		return nil, fmt.Errorf("the answering grant of %s: %w", identity, err)
	}
	c := &callout{
		issuer:      issuer,
		token:       token,
		tokenExpiry: expiry,
		store:       signedGrant(natsgrant.CatchupStore()),
		answering:   signedGrant(answering),
	}
	for _, url := range urls {
		conn, err := natsgo.Connect(url,
			natsgo.Nkey(servicePublic, service.Sign),
			natsgo.Name("catchuprig-callout"),
			natsgo.MaxReconnects(-1),
		)
		if err != nil {
			c.close()
			return nil, fmt.Errorf("connect the callout to %s: %w", url, err)
		}
		c.conns = append(c.conns, conn)
		if _, err := conn.QueueSubscribe("$SYS.REQ.USER.AUTH", calloutQueue, c.answer); err != nil {
			c.close()
			return nil, fmt.Errorf("subscribe the callout on %s: %w", url, err)
		}
		if err := conn.Flush(); err != nil {
			c.close()
			return nil, fmt.Errorf("flush the callout's subscription on %s: %w", url, err)
		}
	}
	return c, nil
}

func (c *callout) close() {
	for _, conn := range c.conns {
		conn.Close()
	}
}

// tokenExpiry is the exp of token, a JWT in a projected ServiceAccount token's form.
func tokenExpiry(token string) (time.Time, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, errors.New("the token is no JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, fmt.Errorf("decode the token's payload: %w", err)
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp == 0 {
		return time.Time{}, errors.New("the token names no exp")
	}
	return time.Unix(claims.Exp, 0), nil
}

// answer answers msg, one authorization request.
func (c *callout) answer(msg *natsgo.Msg) {
	claims, err := jwt.DecodeAuthorizationRequestClaims(string(msg.Data))
	if err != nil {
		return
	}
	options := claims.ConnectOptions
	var (
		grant   testnats.Grant
		expires time.Time
		refusal string
	)
	switch {
	case options.Password != c.token || !time.Now().Before(c.tokenExpiry):
		refusal = "the password is not the rig's live token"
	case options.Username == natscred.CatchupStoreUser:
		grant, expires = c.store, c.tokenExpiry
	case options.Username == natscred.CatchupAnswerUser:
		grant, expires = c.answering, c.tokenExpiry
		if capped := time.Unix(claims.IssuedAt, 0).Add(contracts.CatchupSendingLife); capped.Before(expires) {
			expires = capped
		}
	default:
		refusal = "the user is no kind of catch-up's"
	}
	response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
	response.Audience = claims.Server.ID
	if refusal == "" {
		user := jwt.NewUserClaims(claims.UserNkey)
		// In configuration mode the account a user's audience names is the account it joins.
		user.Audience = testnats.CatchupStoreAccount
		user.Name = options.Username
		user.Expires = expires.Unix()
		user.Pub.Allow.Add(grant.Publish.Allow...)
		user.Pub.Deny.Add(grant.Publish.Deny...)
		user.Sub.Allow.Add(grant.Subscribe.Allow...)
		user.Sub.Deny.Add(grant.Subscribe.Deny...)
		if response.Jwt, err = user.Encode(c.issuer); err != nil {
			return
		}
	} else {
		response.Error = refusal
	}
	encoded, err := response.Encode(c.issuer)
	if err != nil {
		return
	}
	_ = msg.Respond([]byte(encoded))
}
