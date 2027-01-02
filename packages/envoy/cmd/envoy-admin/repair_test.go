package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
)

const theOperator = "the-token-of-the-operator"

func (s *moveStand) operator(t *testing.T, token string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "operator")
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	s.signIn.OperatorToken = theOperator
	return file
}

func (s *moveStand) repairEnds(t *testing.T, want string, code int, args ...string) (progress string) {
	t.Helper()
	result, progress, exit := s.starts(t, "repair", args...).end(t)
	if result != want || exit != code {
		t.Errorf("repair %v ended with %d and\n%swant %d and\n%s\nstderr:\n%s", args, exit, result, code, want, progress)
	}
	return progress
}

func TestARepairOverTheWire(t *testing.T) {
	t.Parallel()
	s := newMoveStand(t, "")
	s.damage(t)
	before := s.numbers(t)
	operator := s.operator(t, theOperator)
	s.repairEnds(t, "would repair: legacy serves ses_moved. It goes on where it was. Nothing was written.\n", sessionmove.ExitDone, "--operator-token-file", operator, "--check")
	s.repairEnds(t, unreadStays+"  not_operator: the sign-in service does not take the token of --operator-token-file as the operator's, and only the operator gives a path a new link\n",
		sessionmove.ExitRefused, "--operator-token-file", s.operator(t, livetest.Token))
	listed := []string{"--operator-token-file", operator, "--at-path", "legacy", "--at-link-sha256", fmt.Sprintf("%x", sha256.Sum256([]byte(s.signIn.Link)))}
	for _, args := range [][]string{{"--check"}, nil} {
		s.repairEnds(t, unreadStays+"  not_as_listed: its path or the link of its path is no longer the one that --at-path and --at-link-sha256 name. Read both again, and decide again\n",
			sessionmove.ExitRefused, append(args, "--operator-token-file", operator, "--at-path", "legacy", "--at-link-sha256", strings.Repeat("f", 64))...)
	}
	if s.numbers(t) != before || s.signIn.Fences != 0 || s.sent() != 0 {
		t.Errorf("before the repair the command wrote a message, or sent %d requests", s.signIn.Fences+s.sent())
	}
	progress := s.repairEnds(t, "repaired: legacy serves ses_moved. It goes on where it was.\n", sessionmove.ExitDone, listed...)
	if want := "TIME found    the record is damaged. The sign-in service: legacy, and no change\nTIME fenced   requests from before are void\n"; progress != want {
		t.Errorf("the progress was\n%swant\n%s", progress, want)
	}
	s.repairEnds(t, "in order: legacy serves ses_moved. Nothing was written.\n", sessionmove.ExitDone, listed...)
}

func TestAWrongCallOfARepairReachesNobody(t *testing.T) {
	t.Parallel()
	token, link := operatorToken(t), strings.Repeat("a", 64)
	base := []string{"session", "repair", "ses_moved", "--servers", "nats://127.0.0.1:1", "--sign-in-url", "http://127.0.0.1:1", "--token-file", token}
	for _, tc := range []struct {
		args []string
		why  string
	}{
		{base, "--operator-token-file is required"},
		{append(base[:3:3], "--operator-token-file", token), "--servers, --sign-in-url and --token-file are required"},
		{append(base[:2:2], base[3:]...), "name one valid session id"},
		{append(base[:len(base):len(base)], "--operator-token-file", token, "--to", "native"), "a flag or its value cannot be read"},
		{append(base[:len(base):len(base)], "--operator-token-file", token, "--served-roles", "a,all"), "--served-roles: role names stand with commas between them, or the word all stands alone"},
		{append(base[:len(base):len(base)], "--operator-token-file", token, "--without", "ses_other"), "--without is for --all alone"},
		{append(base[:len(base):len(base)], "--operator-token-file", token, "--all"), "--all takes no session"},
		{append(base[:len(base):len(base)], "--operator-token-file", token, "--at-path", "native"), "--at-path and --at-link-sha256 are for one session, and only both together"},
		{append(base[:len(base):len(base)], "--operator-token-file", token, "--at-link-sha256", link), "--at-path and --at-link-sha256 are for one session, and only both together"},
		{append([]string{"session", "repair", "--all", "--at-path", "native", "--at-link-sha256", link}, base[3:]...), "--at-path and --at-link-sha256 are for one session, and only both together"},
		{append(base[:len(base):len(base)], "--operator-token-file", token, "--at-path", "unknown", "--at-link-sha256", link), "--at-path takes legacy or native, and --at-link-sha256 takes 64 lower-case hexadecimal characters"},
		{append(base[:len(base):len(base)], "--operator-token-file", token, "--at-path", "native", "--at-link-sha256", link[1:]), "--at-path takes legacy or native, and --at-link-sha256 takes 64 lower-case hexadecimal characters"},
		{append([]string{"session", "repair", "--all", "--without", "ses other"}, base[3:]...), "a flag or its value cannot be read"},
		{append([]string{"session", "repair", "--all"}, base[3:]...), "--operator-token-file is required"},
	} {
		var out, errout bytes.Buffer
		if code := run(t.Context(), tc.args, nil, &out, &errout); code != sessionmove.ExitUsage || out.Len() != 0 || !strings.HasPrefix(errout.String(), "envoy-admin: "+tc.why+"\nusage: envoy-admin session repair ") {
			t.Errorf("%v ended with %d and\n%s%s", tc.args, code, out.String(), errout.String())
		}
	}
	var out, errout bytes.Buffer
	if code := run(t.Context(), append([]string{"session", "repair", "--all", "--without", "ses_other", "--operator-token-file", token}, base[3:]...), nil, &out, &errout); code != sessionmove.ExitRefused || errout.Len() != 0 ||
		!strings.HasPrefix(out.String(), "refused: the hub was not reached, so no record was read. Nothing was written.\n  no_hub: ") {
		t.Errorf("without a hub --all ended with %d and\n%s%s", code, out.String(), errout.String())
	}
	out.Reset()
	if code := run(t.Context(), []string{"session", "repair", "--help"}, nil, &out, &errout); code != 0 || errout.Len() != 0 {
		t.Errorf("--help ended with %d and\n%s%s", code, out.String(), errout.String())
	}
	named := regexp.MustCompile(`(?m)^  (--[a-z0-9-]+)( <\w+>)?`).FindAllStringSubmatch(out.String(), -1)
	if len(named) == 0 {
		t.Errorf("--help names no flag:\n%s", out.String())
	}
	for _, flag := range named {
		args := []string{"session", "repair", "ses_moved", flag[1]}
		if flag[2] != "" {
			args = append(args, "ses_other")
		}
		errout.Reset()
		if code := run(t.Context(), args, nil, io.Discard, &errout); code != sessionmove.ExitUsage || strings.Contains(errout.String(), "a flag or its value cannot be read") {
			t.Errorf("%v, whose flag the help names, ended with %d and\n%.200s", args, code, errout.String())
		}
	}
}
