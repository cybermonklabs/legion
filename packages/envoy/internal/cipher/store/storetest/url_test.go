package storetest

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestATemplateServerURLThatDoesNotParseIsNeverPrinted(t *testing.T) {
	t.Parallel()
	const planted = "plantedfirstpart"
	raw := "postgres://u:" + planted + "#rest@db.example:5432/postgres"
	if _, err := url.Parse(raw); err == nil || !strings.Contains(errors.Unwrap(err).Error(), planted) {
		t.Fatalf("control: url.Parse of the planted URL answers %v; want an error whose wrapped error quotes the password's first part, or this test proves nothing", err)
	}
	_, err := makeTemplate(raw)
	if err == nil {
		t.Fatal("makeTemplate of a URL that does not parse answered no error")
	}
	for _, part := range []string{planted, "rest", "db.example"} {
		if strings.Contains(err.Error(), part) {
			t.Errorf("makeTemplate's error %q prints %q of the URL it could not parse; want no part of it", err, part)
		}
	}
}
