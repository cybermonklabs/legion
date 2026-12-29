package listentry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// List is the complete stored list body. Scope retains the authority's complete JSON form.
// FirstWrite keeps the identity of a renewed list, whose own Write is new. It can stand without
// FirstSeq, since a loss of the log resets the number alone.
// Extra retains fields unknown to this build when an entry is renewed or written back.
type List struct {
	ContextID    string                     `json:"context_id"`
	Scope        json.RawMessage            `json:"scope"`
	Topics       []string                   `json:"topics,omitempty"`
	ListID       string                     `json:"list_id"`
	RestsOn      *uint64                    `json:"rests_on"`
	FirstSeq     *uint64                    `json:"first_seq,omitempty"`
	FirstWrite   string                     `json:"first_write,omitempty"`
	Waiting      *Waiting                   `json:"waiting,omitempty"`
	TakenOff     map[string][]string        `json:"taken_off"`
	LeftOut      uint64                     `json:"left_out"`
	LeftOutSince *int64                     `json:"left_out_since,omitempty"`
	Owner        string                     `json:"owner,omitempty"`
	SignIn       bool                       `json:"sign_in"`
	From         *Position                  `json:"from,omitempty"`
	CameBy       *uint64                    `json:"came_by,omitempty"`
	LeftBy       *uint64                    `json:"left_by,omitempty"`
	Ended        string                     `json:"ended,omitempty"`
	Handover     *HandoverTo                `json:"handover,omitempty"`
	CameBack     *CameBack                  `json:"came_back,omitempty"`
	Extra        map[string]json.RawMessage `json:"-"`
}

// Position names a log number under its own identity.
type Position struct {
	LogID  string `json:"log_id"`
	LogSeq uint64 `json:"log_seq"`
	extra  map[string]json.RawMessage
}

// Waiting records topics not yet judged and the beginning of their possible gap.
type Waiting struct {
	Since  int64    `json:"since"`
	Topics []string `json:"topics"`
	extra  map[string]json.RawMessage
}

// HandoverTo preserves the successor and the entry whose rights the handover repeats.
// OfWrite is the identity of the repeated list, since OfList can name another list after a loss of the log.
type HandoverTo struct {
	To      string `json:"to"`
	Since   int64  `json:"since"`
	OfList  uint64 `json:"of_list"`
	OfWrite string `json:"of_write,omitempty"`
	OwnEnd  bool   `json:"own_end"`
	extra   map[string]json.RawMessage
}

// CameBack records projects regained since an earlier list entry under the current log.
type CameBack struct {
	After    uint64   `json:"after"`
	Projects []string `json:"projects"`
	Others   bool     `json:"others"`
	extra    map[string]json.RawMessage
}

type listFields List

const cameBackProjectsMax = 16

var (
	listNames         = []string{"context_id", "scope", "topics", "list_id", "rests_on", "first_seq", "first_write", "waiting", "taken_off", "left_out", "left_out_since", "owner", "sign_in", "from", "came_by", "left_by", "ended", "handover", "came_back"}
	projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)
)

// DecodeList reads a whole stored body without assigning header or outer-message facts.
func DecodeList(body []byte) (List, error) {
	if len(body) > native.SessionListMaxBytes {
		return List{}, fmt.Errorf("listentry: the stored list exceeds %d bytes", native.SessionListMaxBytes)
	}
	fields, err := object(body)
	if err != nil {
		return List{}, err
	}
	for _, name := range []string{"context_id", "scope", "list_id", "rests_on", "sign_in", "taken_off", "left_out"} {
		if _, ok := fields[name]; !ok {
			return List{}, fmt.Errorf("listentry: %s is missing", name)
		}
	}
	var out listFields
	if err := json.Unmarshal(body, &out); err != nil {
		return List{}, fmt.Errorf("listentry: read the list body: %w", err)
	}
	list := List(out)
	if !native.ValidContextID(list.ContextID) || !validID(list.ListID) {
		return List{}, errors.New("listentry: the list has a malformed context or list identity")
	}
	if _, err := object(list.Scope); err != nil {
		return List{}, fmt.Errorf("listentry: read scope: %w", err)
	}
	if list.TakenOff == nil || list.LeftOut > native.JSONSequenceMax {
		return List{}, errors.New("listentry: taken_off or left_out has no stored value")
	}
	for _, n := range []*uint64{list.RestsOn, list.FirstSeq, list.CameBy, list.LeftBy} {
		if n != nil && (*n == 0 || *n > native.JSONSequenceMax) {
			return List{}, errors.New("listentry: a list number is outside the stored range")
		}
	}
	if err := checkIdentity(fields, "first_write", list.FirstWrite); err != nil {
		return List{}, err
	}
	if list.Handover != nil {
		if list.Ended != "" || !native.ValidNativeSessionID(list.Handover.To) || list.Handover.OfList == 0 || list.Handover.OfList > native.JSONSequenceMax || list.Handover.Since < 0 {
			return List{}, errors.New("listentry: the handover is malformed")
		}
	} else if list.Topics == nil {
		return List{}, errors.New("listentry: only a handover may omit topics")
	}
	switch list.Ended {
	case "":
	case "session":
		if len(list.Topics) != 0 {
			return List{}, errors.New("listentry: a session's own end has topics")
		}
	case "move":
		if list.LeftBy == nil || list.CameBy == nil {
			return List{}, errors.New("listentry: a move end needs its change numbers")
		}
	default:
		return List{}, errors.New("listentry: the stored end has an unknown kind")
	}
	if list.From != nil && (!validID(list.From.LogID) || list.From.LogSeq > native.JSONSequenceMax) {
		return List{}, errors.New("listentry: from has an invalid identity or number")
	}
	if list.Owner != "" && !native.ValidContextOwner(list.Owner) {
		return List{}, errors.New("listentry: the owner is malformed")
	}
	if list.Waiting != nil && (list.Waiting.Since < 0 || list.Waiting.Topics == nil) {
		return List{}, errors.New("listentry: waiting is malformed")
	}
	if list.CameBack != nil {
		if list.CameBack.After > native.JSONSequenceMax || list.CameBack.Projects == nil || len(list.CameBack.Projects) > cameBackProjectsMax {
			return List{}, errors.New("listentry: came_back is malformed")
		}
		for _, project := range list.CameBack.Projects {
			if !projectKeyPattern.MatchString(project) {
				return List{}, errors.New("listentry: came_back holds a malformed project key")
			}
		}
	}
	for _, name := range listNames {
		delete(fields, name)
	}
	list.Extra = fields
	return list, nil
}

// EncodeList preserves unknown fields and writes wildcard topics without HTML escapes.
func EncodeList(list List) ([]byte, error) {
	known, err := encode(listFields(list))
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(known, &fields); err != nil {
		return nil, err
	}
	if list.Topics != nil {
		fields["topics"], err = encode(list.Topics)
		if err != nil {
			return nil, err
		}
	}
	fields["scope"] = list.Scope
	for name, nested := range map[string]json.Marshaler{"from": list.From, "waiting": list.Waiting, "handover": list.Handover, "came_back": list.CameBack} {
		if _, present := fields[name]; !present {
			continue
		}
		fields[name], err = nested.MarshalJSON()
		if err != nil {
			return nil, err
		}
	}
	for name, value := range list.Extra {
		if slices.Contains(listNames, name) {
			return nil, fmt.Errorf("listentry: extra field %s replaces a known field", name)
		}
		fields[name] = value
	}
	out, err := writeObject(fields)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeList(out); err != nil {
		return nil, err
	}
	return out, nil
}

func encode(value any) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte{'\n'}), nil
}

func writeObject(fields map[string]json.RawMessage) ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, name := range slices.Sorted(maps.Keys(fields)) {
		value := fields[name]
		if !json.Valid(value) {
			return nil, fmt.Errorf("listentry: %s is not JSON", name)
		}
		if i > 0 {
			out.WriteByte(',')
		}
		key, err := encode(name)
		if err != nil {
			return nil, err
		}
		out.Write(key)
		out.WriteByte(':')
		out.Write(value)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

func object(body []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("listentry: the stored value is not a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key := name.(string)
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("listentry: field %s occurs twice", key)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		fields[key] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("listentry: bytes follow the stored object")
	}
	return fields, nil
}

func validID(value string) bool {
	if len(value) == 0 || len(value) > 97 {
		return false
	}
	for _, c := range value {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}
