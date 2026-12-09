//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"google.golang.org/api/option"
)

func TestAuditExportFixtureReferenceKeepsNumbersAndRedactsValues(t *testing.T) {
	t.Parallel()
	input := `{"calls":[{"key":"` + exportAWSShape + `","verdict":"deny","raw_answer":"` + exportAWSShape + `","error":"bad"}],"applied":false,"number":9007199254740993123456789}`
	want := `{"calls":[{"key":"` + exportAWSShape + `","verdict":"deny","raw_answer":"[redacted]","error":"bad"}],"applied":false,"number":9007199254740993123456789}`
	var got bytes.Buffer
	if err := exportReferenceJSON(&got, []byte(input), "judged", audit.KindRequestJudged); err != nil {
		t.Fatal(err)
	}
	if got.String() != want {
		t.Fatal("independent fixture reference changed key order, number lexeme, kept key, or redacted model value")
	}
	got.Reset()
	if err := exportReferenceJSON(&got, []byte(`{"reason":"`+exportAWSShape+`","state":"pending"}`), "facts", audit.KindRequestJudged); err != nil {
		t.Fatal(err)
	}
	if got.String() != `{"reason":"[redacted]","state":"pending"}` {
		t.Fatal("fixture facts reference did not preserve its caller/broker field distinction")
	}
	cut := strings.Repeat("a", 246) + strings.Join([]string{"gh", "p_", "AAAAAA"}, "")
	for _, command := range []struct{ input, want string }{
		{`[` + exportJSON(cut) + `,null,"\u0000雪"]`, `[` + exportJSON(strings.Repeat("a", 246)+"[redacted]") + `,"",` + exportJSON("\ufffd雪") + `]`},
		{`[` + exportJSON(strings.Repeat("a", 254)+"雪tail") + `]`, `[` + exportJSON(strings.Repeat("a", 254)) + `]`},
		{`[` + strings.Repeat(`"arg",`, 34) + `null]`, `[` + strings.TrimSuffix(strings.Repeat(`"arg",`, 32), ",") + `]`},
		{`[]`, `[]`},
		{`null`, `null`},
		{`[` + exportJSON(cut) + `,null,900719925474099312345,{"key":"xoxb-a!"}]`, `[` + exportJSON(cut) + `,null,900719925474099312345,{"key":"[redacted]!"}]`},
	} {
		detail, want := `{"command":`+command.input+`}`, `{"command":`+command.want+`}`
		for _, policy := range []string{"grant-used", "facts"} {
			raw, expected := detail, want
			if policy == "facts" {
				raw, expected = `{"raw":`+detail+`}`, `{"raw":`+want+`}`
			}
			got.Reset()
			if err := exportReferenceJSON(&got, []byte(raw), policy, audit.KindGrantUsed); err != nil || got.String() != expected {
				t.Fatalf("reference %s command differs from its semantic expectation: %v", policy, err)
			}
		}
	}
	for _, bad := range []string{`{"x":`, `{"x":1} {}`, `[1,]`} {
		got.Reset()
		if err := exportReferenceJSON(&got, []byte(bad), "text", audit.KindRequestJudged); err == nil {
			t.Fatal("fixture reference accepted malformed or trailing input")
		}
	}
}

func TestAuditExportStorageFaultsReachRealGCSClient(t *testing.T) {
	t.Parallel()
	stand := newExportStorage(t)
	client, err := auditexport.NewGCS(context.Background(), "audit-runtime", option.WithEndpoint(stand.server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(strings.Repeat("bounded-fixture-", 128))
	stand.arm(exportUpload("fixture"), exportStorageAction{Fail: true})
	if _, err := client.Create(context.Background(), "fixture", "application/octet-stream", nil, body); err == nil {
		t.Fatal("real GCS client did not observe the pre-create failure")
	}
	if _, _, held := stand.gcs.Object("fixture"); held {
		t.Fatal("pre-create failure stored an object")
	}
	stand.arm(exportUpload("fixture"), exportStorageAction{Lose: true})
	if _, err := client.Create(context.Background(), "fixture", "application/octet-stream", nil, body); err == nil {
		t.Fatal("real GCS client did not observe a lost create response")
	}
	if _, got, held := stand.gcs.Object("fixture"); !held || !bytes.Equal(got, body) {
		t.Fatal("lost response did not leave the actual stored bytes")
	}
	stand.arm(func(r exportStorageRequest) bool { return r.Method == http.MethodGet && r.Key == "fixture" && r.Media }, exportStorageAction{Cut: 17})
	object, err := client.Open(context.Background(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(object.Body)
	_ = object.Body.Close()
	if len(got) != 17 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("media-body cut produced bytes=%d error=%v; want 17 and the native read error", len(got), err)
	}
	stand.hide("fixture", true)
	if _, err := client.Open(context.Background(), "fixture"); err == nil {
		t.Fatal("missing-object seed remained readable through the real GCS client")
	}
}
