//go:build testhooks

package apitest

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func RefusalRecordFields(record slog.Record) map[string]string {
	fields := map[string]string{}
	record.Attrs(func(attr slog.Attr) bool {
		fields[attr.Key] = attr.Value.String()
		return true
	})
	return fields
}

func RequireOwnConversionLog(t *testing.T, records []slog.Record, canary, message, code string, status int, operation string) {
	t.Helper()
	found := 0
	for _, record := range records {
		fields := RefusalRecordFields(record)
		if strings.Contains(record.Message+fmt.Sprint(fields), canary) {
			t.Errorf("the API log holds the canary: %v", fields)
		}
		if record.Message != message {
			continue
		}
		found++
		if _, present := fields["operation"]; !present {
			t.Error("the conversion log omits its operation field")
		}
		if fields["code"] != code || fields["status"] != fmt.Sprint(status) || fields["operation"] != operation || fields["error_types"] == "" || fields["site"] == "" {
			t.Errorf("conversion fields = %v, want %s, %d, %s and safe error fields", fields, code, status, operation)
		}
	}
	if found != 1 {
		t.Errorf("found %d conversion warnings %q, want one", found, message)
	}
}
