package access

import (
	"context"
	"slices"
	"strings"
)

type hiddenKey struct{}

type hiddenNames struct{ ids, issues []string }

// Hide marks ids and the keys of issues that a request names and its caller may not see. The route
// goes on, so that it refuses them where it refuses one that does not exist, and with its words.
func Hide(ctx context.Context, ids, issues []string) context.Context {
	held, _ := ctx.Value(hiddenKey{}).(hiddenNames)
	return context.WithValue(ctx, hiddenKey{}, hiddenNames{
		ids: slices.Concat(held.ids, ids), issues: slices.Concat(held.issues, issues),
	})
}

// WithHiddenOf marks in ctx what from marks too. What ctx marks stays, since it also holds the names of a body.
func WithHiddenOf(ctx, from context.Context) context.Context {
	held, marked := from.Value(hiddenKey{}).(hiddenNames)
	if !marked {
		return ctx
	}
	return Hide(ctx, held.ids, held.issues)
}

// HidesID is whether the id was marked.
func HidesID(ctx context.Context, id string) bool {
	held, _ := ctx.Value(hiddenKey{}).(hiddenNames)
	if len(held.ids) == 0 {
		return false
	}
	canonical, ok := CanonicalID(id)
	return ok && slices.Contains(held.ids, canonical)
}

// HidesIssue is whether the issue's key was marked.
func HidesIssue(ctx context.Context, key string) bool {
	held, _ := ctx.Value(hiddenKey{}).(hiddenNames)
	return slices.Contains(held.issues, key)
}

// CanonicalID is a uuid as PostgreSQL writes it, for a value that PostgreSQL reads as one.
func CanonicalID(value string) (string, bool) {
	if strings.HasPrefix(value, "{") {
		if !strings.HasSuffix(value, "}") {
			return "", false
		}
		value = value[1 : len(value)-1]
	}
	digits := make([]byte, 0, 32)
	for index := range len(value) {
		c := value[index]
		switch {
		case c == '-' && len(digits) > 0 && len(digits)%4 == 0 && len(digits) < 32 && value[index-1] != '-':
		case len(digits) < 32 && ('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'):
			digits = append(digits, c|0x20)
		default:
			return "", false
		}
	}
	if len(digits) != 32 || strings.HasSuffix(value, "-") {
		return "", false
	}
	return string(digits[:8]) + "-" + string(digits[8:12]) + "-" + string(digits[12:16]) + "-" + string(digits[16:20]) + "-" + string(digits[20:]), true
}

// HidesTarget reports whether the item with the id or the issue with the key was hidden.
func HidesTarget(ctx context.Context, id, key string) bool {
	return HidesID(ctx, id) || HidesIssue(ctx, key)
}
