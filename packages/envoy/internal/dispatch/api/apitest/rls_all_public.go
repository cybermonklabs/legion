//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
)

func AllPublicDifference(got, want *httptest.ResponseRecorder, volatile []VolatileMember) string {
	if got.Code != want.Code {
		return fmt.Sprintf("the request store answers %d %s, and the current-source owner arm %d %s", got.Code, CutBody(got.Body.String()), want.Code, CutBody(want.Body.String()))
	}
	if bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
		return ""
	}
	var gotBody, wantBody any
	if json.Unmarshal(got.Body.Bytes(), &gotBody) != nil || json.Unmarshal(want.Body.Bytes(), &wantBody) != nil {
		return fmt.Sprintf("the request store's body is\n%s\nand the current-source owner arm's\n%s", CutBody(got.Body.String()), CutBody(want.Body.String()))
	}
	left := make([]string, 0, len(volatile))
	for _, member := range volatile {
		DropMember(gotBody, strings.Split(member.Path, "."))
		DropMember(wantBody, strings.Split(member.Path, "."))
		left = append(left, member.Path+" ("+member.Reason+")")
	}
	differences := MemberDifferences("", gotBody, wantBody, nil)
	switch {
	case len(differences) > 0:
		return fmt.Sprintf("the request store's answer, but for [%s], differs from the current-source owner arm's in %d members (request store first):\n  %s", strings.Join(left, "; "), len(differences), strings.Join(differences, "\n  "))
	case len(volatile) == 0:
		return fmt.Sprintf("the two bodies hold the same JSON in other bytes:\n%s\nand\n%s", CutBody(got.Body.String()), CutBody(want.Body.String()))
	}
	return ""
}
