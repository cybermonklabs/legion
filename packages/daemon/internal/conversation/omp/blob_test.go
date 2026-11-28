package omp

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/conversation"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

func TestReadKeepsRawFieldsBesideRestoredBlob(t *testing.T) {
	const args = `{"zeta":"<a & b>` + "\u2028\u2029" + `", "alpha":1.00e+0}`
	const metadata = `{"z":"<&>","a":0}`
	const ref = `"\u0062lob:sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	const native = `{"type":"openaiResponsesHistory", "provider":"openai", "items":[{"id":"ig_fixture","type":"image_generation_call","result":` + ref + `,"status":"completed"}]}`
	const call = `[{"type":"toolCall","name":"read","id":"call_fixture","arguments":` + args + `,"providerMetadata":` + metadata + `}]`
	f := newFixture()
	f.add(withMessageFields(assistantEntry("openai", conversation.OpenAIResponses, "gpt-other", "toolUse", call), `,"providerPayload":`+native))
	f.add(toolResultEntry("call_fixture", "read", "Done.", false))
	f.add(assistantEntry("openai", conversation.OpenAIResponses, "gpt-test", "stop", `[{"type":"text","text":"Seen."}]`))
	resolve := func(key string) ([]byte, error) {
		if key != strings.Repeat("a", 64) {
			t.Fatalf("resolver received unexpected key %q", key)
		}
		return []byte("plum"), nil
	}
	blobs := sessionBlobs{read: resolve}
	original := []byte(" \t" + f.lines[1] + " \t")
	line, err := blobs.restoreEntry(original)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Replace(original, []byte(ref), []byte(`"cGx1bQ=="`), 1)
	if !bytes.Equal(line, want) {
		t.Fatalf("restored entry = %s\nwant %s", line, want)
	}
	got, err := Read(f.bytes(), Options{BlobResolver: resolve})
	if err != nil {
		t.Fatal(err)
	}
	callBlock := got.Messages[0].Content[0]
	if string(callBlock.Arguments) != args || string(callBlock.ProviderMetadata) != metadata {
		t.Fatalf("arguments %s and metadata %s changed beside a restored image", callBlock.Arguments, callBlock.ProviderMetadata)
	}
}

// JSON.parse keeps only the last duplicate property, so the pin never reads
// a blob in an earlier duplicate.
func TestReadIgnoresShadowedBlobReference(t *testing.T) {
	shadowed := blobPrefix + strings.Repeat("b", 64)
	f := newFixture()
	f.add(`{"type":"message","message":{"role":"user","content":[{"type":"image","mimeType":"image/png","data":"cGx1bQ==","providerFile":{"image_url":` + quote(shadowed) + `,"image_url":"kept"}}],"timestamp":1}}`)
	f.add(claudeEntry("stop", `[{"type":"text","text":"Seen."}]`))
	_, err := Read(f.bytes(), Options{BlobResolver: func(key string) ([]byte, error) {
		return nil, errors.New("read shadowed blob " + key)
	}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestThePinnedOhMyPiKeepsToolArgumentsBesideRestoredBlob(t *testing.T) {
	const provider, model = "openai", "gpt-test"
	const args = `{"zeta":"<a & b>` + "\u2028" + `","alpha":1}`
	endpoint := newOpenAIStandIn(t)
	rig := newOMPRigForProviderModel(t, conversation.OpenAIResponses, provider, model, endpoint)
	setStandInModalities(t, rig, false)
	rig.run(t, "", "Initial request.")
	path := rig.sessionFile(t)
	initial, err := ReadFile(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(rig.home, ".omp", "agent", "blobs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := base64.StdEncoding.DecodeString(attachmentFixturePNG)
	if err != nil {
		t.Fatal(err)
	}
	hash := ompsessions.Summarize(body).SHA256
	if err := os.WriteFile(filepath.Join(dir, hash), body, 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fixture{last: initial.Leaf}
	f.add(withMessageFields(assistantEntry(provider, conversation.OpenAIResponses, "gpt-other", "toolUse",
		`[{"type":"toolCall","id":"call_args|fc_args","name":"read","arguments":`+args+`}]`),
		`,"providerPayload":{"type":"openaiResponsesHistory","provider":"openai","items":[{"type":"image_generation_call","id":"ig_args","result":`+quote(blobPrefix+hash)+`,"status":"completed"}]}`))
	f.add(toolResultEntry("call_args|fc_args", "read", "Done.", false))
	appendRaw(t, path, string(f.bytes()))
	before, err := ReadFile(path, Options{BlobResolver: func(key string) ([]byte, error) {
		return os.ReadFile(filepath.Join(dir, key))
	}})
	if err != nil {
		t.Fatal(err)
	}
	var readerArgs []string
	for _, m := range before.Messages {
		for _, b := range m.Content {
			if b.Type == conversation.ToolCall && b.ToolName == "read" {
				readerArgs = append(readerArgs, b.ToolCallID+" "+string(b.Arguments))
			}
		}
	}
	if len(readerArgs) != 1 || !strings.HasSuffix(readerArgs[0], " "+args) {
		t.Errorf("reader calls = %q, want one with the session's argument bytes %q", readerArgs, args)
	}
	rig.run(t, path, "Follow-up.")
	input := requestInput(t, endpoint.last(t), sessionContent(t, path))
	itemCarriedOnce(t, input, func(item map[string]any) bool {
		return item["type"] == "function_call" && item["call_id"] == "call_args" && item["arguments"] == args
	}, "pinned function call with the session's argument order and characters")
}
