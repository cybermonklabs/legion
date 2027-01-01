//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

const ReleaseOneFramesFixture = "../../../../../cmd/listener/testdata/release_one_direct_post_frames.json"

const DirectReplyAnswersFixture = "../../../../../../contracts/fixtures/no_route_answers.json"

const (
	FrameDirectPost        = "direct post"
	FrameDirectReply       = "reply in a direct conversation"
	FrameBroadcastCopy     = "broadcast copy"
	FrameRewriteQuestion   = "Ask Rewrite side question"
	FrameDefineQuestion    = "Define side question"
	FrameCarriedDirectPost = "carried direct post"
)

var ReleaseOneFrameKinds = []string{
	FrameDirectPost, FrameDirectReply, FrameBroadcastCopy, FrameRewriteQuestion, FrameDefineQuestion,
	FrameCarriedDirectPost,
}

const (
	ReleaseOneStopped = InterruptTestSession
	ReleaseOneGone    = "s-gone"
	ReleaseOneRole    = "r-alpha"
)

const (
	ReleaseOneProject     = "REL"
	ReleaseOneDaemonToken = "release-one-daemon"
)

const BaseWriteMarker = "/* a base process's write */"

type SendLog struct {
	Url string

	Mu    sync.Mutex
	Sends []listenerwire.SendRequest
}

func NewSendLog(t *testing.T, upstream string) *SendLog {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("parse the stand-in listener's address %q: %v", upstream, err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.Transport = &http.Transport{}
	l := &SendLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read a send at the send log: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var send listenerwire.SendRequest
			if err := json.Unmarshal(body, &send); err != nil {
				t.Errorf("decode a send at the send log: %v", err)
			}
			l.Mu.Lock()
			l.Sends = append(l.Sends, send)
			l.Mu.Unlock()
			r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		}
		forward.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	l.Url = server.URL
	return l
}

type FixtureFrame struct {
	Kind  string          `json:"kind"`
	Frame json.RawMessage `json:"frame"`
}

type CapturedFrame struct {
	To    string          `json:"-"`
	Raw   json.RawMessage `json:"-"`
	Event struct {
		Type    string `json:"type"`
		Payload struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"payload"`
	} `json:"event"`
	Delivery struct {
		CommentID string `json:"comment_id"`
	} `json:"delivery"`
}

func (frame CapturedFrame) Post() string {
	if frame.Delivery.CommentID != "" {
		return frame.Delivery.CommentID
	}
	return frame.Event.Payload.ID
}

const ReleaseOneUUID = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

const EmbedQueueColumns = `{embedding,model,embedded_hash,embedded_at,attempt_count,confirmed_failures,next_attempt_at,pending_since,dead,dead_model}`

var AuditedRows = map[string]struct{ Post, Of string }{
	"messages":                       {Post: `$1->>'id'`},
	"message_deliveries":             {Post: `$1->>'message_id'`},
	"message_blocks":                 {Post: `$1->>'message_id'`},
	"message_block_state":            {Post: `$1->>'message_id'`},
	"message_block_refs":             {Post: `$1->>'message_id'`},
	"message_send_request_keys":      {Post: `$1->>'message_id'`},
	"user_agent_thread_dismissed":    {Post: `$1->>'message_id'`},
	"post_body_history":              {Post: `$1->>'message_id'`, Of: `$1->>'message_id' is not null`},
	"going_request_posts":            {Post: `$1->>'message_id'`, Of: `$1->>'message_id' is not null`},
	"item_person_mentions":           {Post: `$1->>'message_id'`, Of: `$1->>'message_id' is not null`},
	"ask_rewrites":                   {Post: `$1->>'question_message'`, Of: `$1->>'question_message' is not null`},
	"outbox_role_undelivered_notes":  {Post: `$1->>'message_id'`, Of: `$1->>'message_id' is not null`},
	"request_keys":                   {Post: `$1->'recovery'->>'message_id'`, Of: `coalesce($1->'recovery' ? 'message_id', false)`},
	"kept_delivery_expiries":         {Post: `$1->>'post_id'`, Of: `$1->>'post_kind' = 'message'`},
	"embeddings":                     {Post: `$1->>'id'`, Of: `$1->>'kind' in ('message_block', 'message')`},
	"embedding_queue":                {Post: `$1->>'id'`, Of: `$1->>'kind' = 'message_block'`},
	"embedding_window_states":        {Post: `$1->>'owner_key'`, Of: `$1->>'kind' = 'message_block'`},
	"refs":                           {Post: `$1->>'from_id'`, Of: `$1->>'from_kind' = 'message'`},
	"word_questions":                 {Post: `$1->>'answers'`, Of: `$1->>'answers' like 'message:%'`},
	"refs_grammar_owed":              {Post: `$1->>'id'`, Of: `$1->>'kind' = 'message'`},
	"block_grammar_owed":             {Post: `$1->>'id'`, Of: `$1->>'kind' = 'message'`},
	"refs_forms_owed":                {Post: `$1->>'id'`, Of: `$1->>'kind' = 'message'`},
	"refs_decisions_forms_owed":      {Post: `$1->>'id'`, Of: `$1->>'kind' = 'message'`},
	"refs_result_forms_owed":         {Post: `$1->>'id'`, Of: `$1->>'kind' = 'message'`},
	"refs_store_forms_owed":          {Post: `$1->>'id'`, Of: `$1->>'kind' = 'message'`},
	"refs_decisions_forms_seed_owed": {Post: `$1->>'id'`, Of: `$1->>'kind' = 'message'`},
	"refs_one_source_owed":           {Post: `$1->>'id'`, Of: `$1->>'kind' = 'message'`},
	"refs_one_source_seed_owed":      {Post: `$1->>'id'`, Of: `$1->>'kind' = 'message'`},
	"user_issue_state": {
		Post: `(select e from jsonb_array_elements_text($1->'dismissed') e where e like 'pinned_items:message:%' limit 1)`,
		Of:   `exists (select 1 from jsonb_array_elements_text($1->'dismissed') e where e like 'pinned_items:message:%')`,
	},
}

func SqlLiteral(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "''") + "'"
}

type AuditedWrite struct {
	Table, Op, Post string
	Depth           int
}

type AppendedMessageEvent struct {
	Kind, Post string
}
