package hook

import (
	"context"
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchsettings"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

// OpenAsksRead is one read of the session's open asks: the snapshot and its cut, or the Reason the
// read failed.
type OpenAsksRead struct {
	Snapshot any
	AsOf     *string
	Reason   string
}

// openAsksRead is session-hook's openAsksRead: the wait from CLAUDE_ENVOY_OPEN_ASKS_TIMEOUT_MS, then
// the detached reader for a device login, else ReadOpenAsks.
func openAsksRead(ctx context.Context, run *Run, dispatch dispatchsettings.Settings, session, cwd string) OpenAsksRead {
	return ReadOpenAsks(ctx, run, dispatch, session, 3*time.Second, "claude-envoy-hooks/1.0.0")
}

// ReadOpenAsks is readOpenAsks: one open-asks read within wait.
func ReadOpenAsks(ctx context.Context, run *Run, dispatch dispatchsettings.Settings, session string, wait time.Duration, userAgent string) OpenAsksRead {
	return OpenAsksRead{Reason: "the open-asks read is not ported yet"}
}

// FormatOpenAsksSummary is formatOpenAsksSummary(snapshot, linkBase, {asOf}). An error is one the
// Bun hook crashes with, such as the TypeError of an ask with no owner.
func FormatOpenAsksSummary(snapshot any, linkBase string, asOf *string) (string, error) {
	return "", errors.New("the open-asks summary is not ported yet")
}

// LinkBaseOf is linkBaseOf(url): the base that the summary's links start with.
func LinkBaseOf(url string) string { return url }

// OpenAskAge is openAskAge(seconds): the age of an ask in its largest two units.
func OpenAskAge(seconds any) string {
	value, ok := seconds.(float64)
	if !ok {
		return "NaNd NaNh"
	}
	n := int64(math.Max(0, math.Floor(value)))
	switch {
	case n < 60:
		return strconv.FormatInt(n, 10) + "s"
	case n < 3600:
		if n%60 != 0 {
			return strconv.FormatInt(n/60, 10) + "m " + strconv.FormatInt(n%60, 10) + "s"
		}
		return strconv.FormatInt(n/60, 10) + "m"
	case n < 86400:
		if n%3600/60 != 0 {
			return strconv.FormatInt(n/3600, 10) + "h " + strconv.FormatInt(n%3600/60, 10) + "m"
		}
		return strconv.FormatInt(n/3600, 10) + "h"
	}
	if n%86400/3600 != 0 {
		return strconv.FormatInt(n/86400, 10) + "d " + strconv.FormatInt(n%86400/3600, 10) + "h"
	}
	return strconv.FormatInt(n/86400, 10) + "d"
}

// OwnerTitle is ownerTitle(owner): "<key>: <title>" of an issue, "<project> / <name>" of a document.
func OwnerTitle(owner any) (string, error) {
	object, ok := owner.(hookkit.Object)
	if !ok {
		return "", &JSError{Class: "TypeError", Message: "Cannot destructure property 'issue' from null or undefined value"}
	}
	if issue, ok := object.Get("issue"); ok {
		if fields, ok := issue.(hookkit.Object); ok {
			key, _ := fields.Get("key")
			title, _ := fields.Get("title")
			return jsString(key) + ": " + jsString(title), nil
		}
	}
	if document, ok := object.Get("document"); ok {
		if fields, ok := document.(hookkit.Object); ok {
			project, _ := fields.Get("project")
			name, _ := fields.Get("name")
			return jsString(project) + " / " + jsString(name), nil
		}
	}
	return "", nil
}

// LinkFor is linkFor(href, linkBase): href resolved against linkBase, or its dispatch:// reference
// when linkBase is "".
func LinkFor(href any, linkBase string) string {
	text := jsString(href)
	if linkBase != "" {
		base, err := url.Parse(linkBase)
		if err != nil {
			return text
		}
		ref, err := url.Parse(text)
		if err != nil {
			return text
		}
		return base.ResolveReference(ref).String()
	}
	if strings.HasPrefix(text, "/issues/") {
		key, _, _ := strings.Cut(strings.TrimPrefix(text, "/issues/"), "#")
		return "dispatch://" + key
	}
	return text
}
