package fanoutcmd_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/infra/fanoutcmd"
)

func TestTheFanoutCommandRefusesMalformedInputBeforeConnecting(t *testing.T) {
	for _, args := range [][]string{
		{}, {"copied-through"}, {"unknown", "1"}, {"copied-through", "-1"},
		{"copied-through", "1.5"}, {"applied-through", "9007199254740992"},
		{"copied-through", "1", "--servers", "nats://127.0.0.1:1"},
		{"copied-through", "1", "--servers", "nats://127.0.0.1:1", "--seed-file", "a", "--token-file", "b"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var out, errs bytes.Buffer
			if code := fanoutcmd.Command(context.Background(), args, &out, &errs); code != 2 || out.Len() != 0 || errs.Len() == 0 {
				t.Fatalf("Command = %d, stdout %q, stderr %q; want usage refusal", code, out.String(), errs.String())
			}
		})
	}
}
