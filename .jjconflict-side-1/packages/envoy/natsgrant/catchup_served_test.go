package natsgrant_test

import (
	"regexp"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

// contextRecordsStream is the stream of catch-up's bucket envoy_context_records.
const contextRecordsStream = "KV_envoy_context_records"

// jetStreamAPIWord is a word of the JetStream API's subjects before the stream they name, such as
// STREAM, MSG, GET or DURABLE: no stream name a grant here holds is one.
var jetStreamAPIWord = regexp.MustCompile(`^[A-Z]+$`)

// reachesTheContextRecords reports whether row, an allow entry of a grant, can match a subject of
// envoy_context_records, a * in row matching any one token and a > any tail: one of its keys,
// under $KV.envoy_context_records., or a $JS.API. subject whose stream, the token after the API's
// words, is the bucket's, or a $JS.ACK. or $JS.FC. subject of that stream. A row that names another
// stream there, as Dispatch's direct get of its webhook-redelivery bucket does, takes no subject of
// this bucket, whatever its tail holds.
func reachesTheContextRecords(row string) bool {
	if natsserver.SubjectsCollide(row, "$KV.envoy_context_records.>") {
		return true
	}
	tokens := strings.Split(row, ".")
	return reachesTheStream(tokens, "API", true) || reachesTheStream(tokens, "ACK", false) || reachesTheStream(tokens, "FC", false)
}

// reachesTheStream reports whether tokens can match a subject $JS.<family>., then, where words is
// true, any number of the JetStream API's words, then the bucket's stream.
func reachesTheStream(tokens []string, family string, words bool) bool {
	for i, want := range []string{"$JS", family} {
		switch {
		case i >= len(tokens):
			return false
		case tokens[i] == ">":
			return true
		case tokens[i] != "*" && tokens[i] != want:
			return false
		}
	}
	for _, token := range tokens[2:] {
		switch {
		case token == ">" || token == "*" || token == contextRecordsStream:
			return true
		case !words || !jetStreamAPIWord.MatchString(token):
			return false
		}
	}
	return false
}

// Dispatch's grant reaches envoy_context_records by one row, the direct get of catch-up's served
// key that listenerwire's builder names, and by nothing else: it publishes that subject, and
// refuses a direct get of another key or with no subject, a stream message get, the stream's info,
// a consumer's create, the stream's purge and delete, and a write of the key. No other publish or
// subscribe allow entry of it can match a subject of the bucket. The checker's controls are the
// rows that widen the read past the key, or reach the bucket's stream or keys another way.
func TestDispatchsGrantHoldsOneDirectGetOfTheContextRecords(t *testing.T) {
	t.Parallel()
	served := listenerwire.CatchupServedDirectGetSubject()
	require.Equal(t, "$JS.API.DIRECT.GET.KV_envoy_context_records.$KV.envoy_context_records.served", served)
	grant := natsgrant.Dispatch("example-dispatch")
	require.True(t, publishes(grant, served), "Dispatch's grant does not publish %s", served)
	for _, refused := range []string{
		"$JS.API.DIRECT.GET.KV_envoy_context_records.$KV.envoy_context_records.h.s1.c1",
		"$JS.API.DIRECT.GET.KV_envoy_context_records",
		"$JS.API.STREAM.MSG.GET.KV_envoy_context_records",
		"$JS.API.STREAM.INFO.KV_envoy_context_records",
		"$JS.API.CONSUMER.CREATE.KV_envoy_context_records",
		"$JS.API.CONSUMER.CREATE.KV_envoy_context_records.reader.$KV.envoy_context_records.served",
		"$JS.API.STREAM.PURGE.KV_envoy_context_records",
		"$JS.API.STREAM.DELETE.KV_envoy_context_records",
		"$KV.envoy_context_records.served",
	} {
		require.False(t, publishes(grant, refused), "Dispatch's grant publishes %s", refused)
	}
	var reaching []string
	for _, entry := range append(append([]string{}, grant.Publish...), grant.Subscribe...) {
		row, _, _ := strings.Cut(entry, " ")
		if row != served && reachesTheContextRecords(row) {
			reaching = append(reaching, entry)
		}
	}
	require.Empty(t, reaching, "Dispatch's grant reaches envoy_context_records by rows other than %s", served)

	t.Run("control: each row that reaches the bucket another way", func(t *testing.T) {
		for _, row := range []string{
			"$JS.API.DIRECT.GET.KV_envoy_context_records.>",
			"$JS.API.DIRECT.GET.KV_envoy_context_records.$KV.envoy_context_records.q.*",
			"$JS.API.STREAM.INFO.KV_envoy_context_records",
			"$JS.API.STREAM.UPDATE.KV_envoy_context_records",
			"$JS.API.STREAM.MSG.DELETE.KV_envoy_context_records",
			"$JS.API.CONSUMER.DURABLE.CREATE.KV_envoy_context_records.x",
			"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_context_records.reader",
			"$JS.API.>",
			"$KV.envoy_context_records.h.>",
			"$JS.ACK.KV_envoy_context_records.>",
			"$JS.FC.*.>",
		} {
			require.True(t, reachesTheContextRecords(row), "the checker passes %s", row)
		}
		for _, row := range []string{
			"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
			"$JS.API.DIRECT.GET.KV_envoy_webhook_redelivery.>",
			"$KV.envoy_webhook_redelivery.>",
			"notifications.>",
			"_INBOX.>",
		} {
			require.False(t, reachesTheContextRecords(row), "the checker refuses %s", row)
		}
	})
}
