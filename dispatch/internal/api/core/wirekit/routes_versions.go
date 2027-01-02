package wirekit

import (
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

func VersionPrefix(version ApiVersion) string {
	if version == ApiV2 {
		return "/api/v2"
	}
	return "/api/v1"
}

type Successor struct {
	Method  string
	Pattern string
	Query   string
	Path    map[string]string
	Deleted bool
	None    string
	Threads string
}

func SuccessorIs(method, target string, bindings ...string) Successor {
	pattern, query, _ := strings.Cut(target, "?")
	next := Successor{Method: method, Pattern: pattern, Query: query}
	for _, binding := range bindings {
		name, value, _ := strings.Cut(binding, "=")
		if next.Path == nil {
			next.Path = map[string]string{}
		}
		next.Path[name] = value
	}
	return next
}

func DeletedFor(method, target string, bindings ...string) Successor {
	next := SuccessorIs(method, target, bindings...)
	next.Deleted = true
	return next
}

func (next Successor) WhenNone(pattern string) Successor {
	next.None = pattern
	return next
}

// ThreadsAt names the route that answers ?order=activity of a list whose other forms next answers.
func (next Successor) ThreadsAt(pattern string) Successor {
	next.Threads = pattern
	return next
}

var (
	JsonBodyLimit   = BodyLimitOf(MaxJSONRequestBytes, ErrJSONTooLarge)
	UploadBodyLimit = BodyLimitOf(KeyedBodyMax, ErrUploadTooLarge)
)

func BodyLimitOf(bytes int64, tooLarge *apicode.Refused) routing.BodyLimit {
	return routing.BodyLimit{Bytes: bytes, Code: tooLarge.Code, Message: tooLarge.Message}
}

func BodyLimitRefusal(limit routing.BodyLimit) *apicode.Refused {
	switch {
	case limit.Code.IsZero():
		return nil
	case limit == UploadBodyLimit:
		return ErrUploadTooLarge
	}
	return Errorf(limit.Code, "%s", limit.Message)
}
