package natscallout

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

const labelKeyBytes = 32

// NewLabel makes the function of Deps.Label from key, the 32 random bytes that the login's database holds. A label is
// envoy-<kind>: and 32 hex digits of a keyed hash over the kind and the id, so it tells an outsider
// nothing, nobody without the key finds by trying what it stands for, and each database has its own.
func NewLabel(key []byte) (func(kind, id string) string, error) {
	if len(key) != labelKeyBytes {
		return nil, fmt.Errorf("natscallout: the key of the connections' labels has %d bytes, not %d", len(key), labelKeyBytes)
	}
	key = slices.Clone(key)
	return func(kind, id string) string {
		hash := hmac.New(sha256.New, key)
		hash.Write([]byte(kind + "\x00" + id))
		return "envoy-" + kind + ":" + hex.EncodeToString(hash.Sum(nil))[:32]
	}, nil
}

type record struct{ kind, id string }

func (d Deps) labels(records ...record) ([]string, error) {
	if d.Label == nil {
		return nil, nil
	}
	label, read := d.Label()
	if !read {
		return nil, refuse(labelLoginDatabase, "the login's database has not been read since the auth service started")
	}
	labels := make([]string, 0, len(records))
	for _, behind := range records {
		if behind.id != "" {
			labels = append(labels, label(behind.kind, behind.id))
		}
	}
	return labels, nil
}

func (d Deps) sessionLabels(answer oauthwire.Introspection, link, list string) ([]string, error) {
	holder, name, _ := strings.Cut(sessionpath.HolderOf(answer.Person, answer.Service), ":")
	return d.labels(
		record{"token", answer.Records.Request},
		record{"credential", answer.Records.Credential},
		record{"signin", answer.Records.SignIn},
		record{"registration", answer.Records.Registration},
		record{"binding", answer.Records.Binding},
		record{holder, name},
		record{"path", link},
		record{"list", list},
	)
}
