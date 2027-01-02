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
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/natscred"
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

// IsLabelKind reports whether a connection can carry a label of kind. A label of another kind finds no
// connection, which says nothing about whether one stands.
func IsLabelKind(kind string) bool {
	switch kind {
	case "token", "credential", "signin", "registration", "binding", "person", "service", "pod", "path", "list", signinlist.LabelKind:
		return true
	}
	return false
}

func (d Deps) labels(records ...record) ([]string, error) {
	labels, unread := d.labelsWhereRead(records...)
	if unread != "" {
		d.Metrics.CountRead(ReadLabelKey, unread)
		return nil, refuse(labelLoginDatabase, "the login's database has not been read since the auth service started")
	}
	return labels, nil
}

func (d Deps) labelsWhereRead(records ...record) (labels []string, unread ReadResult) {
	if d.Label == nil {
		return nil, ""
	}
	label, unread := d.Label()
	if label == nil {
		return nil, unread
	}
	labels = make([]string, 0, len(records))
	for _, behind := range records {
		if behind.id != "" {
			labels = append(labels, label(behind.kind, behind.id))
		}
	}
	return labels, ""
}

func sessionRecords(answer oauthwire.Introspection, link string) []record {
	holder, name, _ := strings.Cut(sessionpath.HolderOf(answer.Person, answer.Service), ":")
	return []record{
		{"token", answer.Records.Request},
		{"credential", answer.Records.Credential},
		{"signin", answer.Records.SignIn},
		{"registration", answer.Records.Registration},
		{"pod", answer.Records.Pod},
		{"service", answer.Records.Account},
		{holder, name},
		{"path", link},
	}
}

// sessionLabels are the records by whose labels a session's connection is found: those of its right, and the sign-in
// service's list of ends where the login rests on it, so that a stop of the list can have each such connection cut. A
// platform's token does not rest on a confirmation of the list, so a service does not carry that label.
func (d Deps) sessionLabels(answer oauthwire.Introspection, link string) []record {
	records := sessionRecords(answer, link)
	if d.SignInList != nil {
		records = append(records, record{signinlist.LabelKind, d.SignInSource})
	}
	return records
}

func serviceRecords(account, pod string) []record {
	return []record{{"service", account}, {"pod", pod}}
}

var clickHouseRecord = record{"service", natscred.ClickHouseUser}
