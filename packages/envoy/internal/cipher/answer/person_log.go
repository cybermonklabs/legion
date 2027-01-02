package answer

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// LogPersonIDs holds the derived key for a broker's opaque log identifiers.
type LogPersonIDs struct{ key []byte }

// NewLogPersonIDs derives the log key from the broker's OAuth issuer secret.
func NewLogPersonIDs(secret []byte) (*LogPersonIDs, error) {
	key, err := hkdf.Key(sha256.New, secret, nil, "cipher log person id v1", sha256.Size)
	if err != nil {
		return nil, err
	}
	return &LogPersonIDs{key: key}, nil
}

// For returns the log ID for an address, or none when there is no person.
func (ids *LogPersonIDs) For(address string) string {
	address = strings.ToLower(strings.TrimSpace(address))
	if address == "" || address == "none" {
		return "none"
	}
	mac := hmac.New(sha256.New, ids.key)
	_, _ = mac.Write([]byte(address))
	return "p_" + hex.EncodeToString(mac.Sum(nil)[:8])
}

var brokerLogPersonIDs atomic.Pointer[LogPersonIDs]

var embeddedLogPersonIDs = sync.OnceValue(func() *LogPersonIDs {
	var secret [sha256.Size]byte
	_, _ = rand.Read(secret[:])
	ids, err := NewLogPersonIDs(secret[:])
	if err != nil {
		panic(err)
	}
	return ids
})

// UseLogPersonIDs installs the shared log identifiers before a broker serves requests.
func UseLogPersonIDs(ids *LogPersonIDs) { brokerLogPersonIDs.Store(ids) }

// LogPersonID uses the broker's installed key, or a process-local key for callers that embed
// broker handlers and do not start cipherd.
func LogPersonID(address string) string {
	if address == "" || address == "none" {
		return "none"
	}
	ids := brokerLogPersonIDs.Load()
	if ids == nil {
		ids = embeddedLogPersonIDs()
	}
	return ids.For(address)
}

var personAddress = regexp.MustCompile(`[\pL\pN][\pL\pN.!#$%&'*+=?^_{}|~-]*@[\pL\pN][\pL\pN-]*(?:\.[\pL\pN][\pL\pN-]*)+`)

// MaskLogText removes email addresses copied into log text and preserves Google service accounts.
func MaskLogText(text string) string {
	if !strings.Contains(text, "@") {
		return text
	}
	return personAddress.ReplaceAllStringFunc(text, func(address string) string {
		if strings.HasSuffix(strings.ToLower(address), ".gserviceaccount.com") {
			return address
		}
		return "[addr]"
	})
}

// MaskLogError copies an error's text for logging when it contains an email address.
func MaskLogError(err error) error {
	if err != nil {
		text := err.Error()
		if masked := MaskLogText(text); masked != text {
			return errors.New(masked)
		}
	}
	return err
}

// MaskLogFields removes copied email addresses from a record's log-only values in place.
func MaskLogFields(fields ...any) []any {
	for i := 0; i < len(fields); i++ {
		if _, key := fields[i].(string); key && i+1 < len(fields) {
			i++
		}
		fields[i] = maskLogValue(fields[i])
	}
	return fields
}

func maskLogValue(value any) any {
	switch held := value.(type) {
	case string:
		return MaskLogText(held)
	case error:
		return MaskLogError(held)
	case slog.Attr:
		return maskLogAttr(held)
	}
	return value
}

func maskLogAttr(attr slog.Attr) slog.Attr {
	value := attr.Value.Resolve()
	if value.Kind() == slog.KindGroup {
		group := slices.Clone(value.Group())
		for i := range group {
			group[i] = maskLogAttr(group[i])
		}
		attr.Value = slog.GroupValue(group...)
	} else {
		attr.Value = slog.AnyValue(maskLogValue(value.Any()))
	}
	return attr
}
