package bus_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatscallout"
)

const serviceTokenAccount = "system:serviceaccount:example-ns:example-dispatch"

func unsignedToken(expiry time.Time) string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": serviceTokenAccount, "iat": time.Now().Unix(), "exp": expiry.Unix()}) + ".unsigned"
}

func readUnsignedToken(_ context.Context, raw string) (account string, google bool, issued, expiry time.Time, err error) {
	_, rest, _ := strings.Cut(raw, ".")
	encoded, _, _ := strings.Cut(rest, ".")
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", false, time.Time{}, time.Time{}, err
	}
	var claims struct {
		Sub      string
		Iat, Exp int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", false, time.Time{}, time.Time{}, err
	}
	return claims.Sub, false, time.Unix(claims.Iat, 0), time.Unix(claims.Exp, 0), nil
}

func TestAServiceKeepsItsConnectionUntilTheHubEndsItsLogin(t *testing.T) {
	t.Parallel()
	hub := testnatscallout.Start(t, "dispatch/example-dispatch/*="+serviceTokenAccount, readUnsignedToken)
	ctx := testwait.Context(t)
	subject := contracts.AgentStreamControlSubject("ses_example")
	session := hub.Admin(t)
	questions, err := session.SubscribeSync(subject)
	require.NoError(t, err)
	require.NoError(t, session.FlushWithContext(ctx))

	tenMinutesLeft := time.Now().Add(2 * time.Second).Truncate(time.Second)
	expiring, later := unsignedToken(tenMinutesLeft.Add(10*time.Minute)), unsignedToken(tenMinutesLeft.Add(50*time.Minute))
	type login struct {
		name string
		conn *nats.Conn
		cuts chan nats.Status
	}
	signIn := func(name string) login {
		t.Helper()
		file := filepath.Join(t.TempDir(), "token")
		require.NoError(t, os.WriteFile(file, []byte(expiring), 0o600))
		conn, err := bus.Dial(name, []string{hub.URL()}, lookupOf(map[string]string{bus.ServiceTokenFileEnvVar: file}), bus.WithPromptReconnect())
		require.NoError(t, err, "the auth service's log:\n%s", hub.ServiceLog())
		t.Cleanup(conn.Close)
		cuts := conn.StatusChanged(nats.RECONNECTING)
		require.NoError(t, os.WriteFile(file, []byte(later), 0o600))
		return login{name, conn, cuts}
	}
	ending, staying := signIn("ending-login"), signIn("staying-login")

	type answer struct {
		text string
		err  error
	}
	ask := func() <-chan answer {
		answers := make(chan answer, 1)
		go func() {
			reply, err := ending.conn.RequestWithContext(ctx, subject, []byte("question"))
			if err != nil {
				answers <- answer{err: err}
				return
			}
			answers <- answer{text: string(reply.Data)}
		}()
		return answers
	}
	held := ask()
	question, err := questions.NextMsgWithContext(ctx)
	require.NoError(t, err)

	cut := testwait.Until(t, "the time at which each token has ten minutes left to pass", func() ([]string, bool) {
		var names []string
		for _, each := range []login{ending, staying} {
			if len(each.cuts) > 0 {
				names = append(names, each.name)
			}
		}
		return names, len(names) > 0 || time.Since(tenMinutesLeft) > time.Second
	})
	require.Empty(t, cut, "a client cut its own connection while the hub still held its login")
	require.NoError(t, question.Respond([]byte("the held answer")))
	require.Equal(t, answer{text: "the held answer"}, testwait.Receive(t, "the answer to the held question", held))

	back := ending.conn.StatusChanged(nats.CONNECTED)
	hub.EndLogin(t, ending.conn)
	testwait.Receive(t, "the connection whose login the hub ended to sign in again", back)
	require.Equal(t, []string{expiring, expiring, later}, hub.Tokens(), "the tokens of the two sign-ins and of the redial")
	next := ask()
	question, err = questions.NextMsgWithContext(ctx)
	require.NoError(t, err)
	require.NoError(t, question.Respond([]byte("the next answer")))
	require.Equal(t, answer{text: "the next answer"}, testwait.Receive(t, "the answer to the question after the redial", next))
	require.Len(t, ending.cuts, 1, "the hub's cut is the only one")
	require.Empty(t, staying.cuts, "the end of one login cut the other connection")
	require.True(t, staying.conn.IsConnected())
}
