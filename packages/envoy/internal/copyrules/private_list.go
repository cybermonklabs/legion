package copyrules

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// PrivateListPrefix is the stored subject prefix of Dispatch's private-projects bucket.
const PrivateListPrefix = "$KV.envoy_private_projects."

// PrivateListRefusedForm identifies a private-list key or value outside Dispatch's stored form.
const PrivateListRefusedForm = "private_list_form"

var privateListProject = regexp.MustCompile(contracts.ProjectKeyPattern)

// PrivateListRefusal judges Dispatch's stored private-list keys and completion marker, never
// interpreting a malformed project value as a public project or an empty list.
func PrivateListRefusal(subject string, headerBlock, body []byte) string {
	key, applies := strings.CutPrefix(subject, PrivateListPrefix)
	if !applies {
		return ""
	}
	if key != "synced" && !privateListProject.MatchString(key) {
		return PrivateListRefusedForm
	}
	operation, refusal := privateListHeaders(headerBlock)
	if refusal != "" {
		return refusal
	}
	if operation == "DEL" {
		if len(body) != 0 {
			return PrivateListRefusedForm
		}
		return ""
	}
	if key == "synced" {
		at, err := time.Parse(time.RFC3339Nano, string(body))
		if err != nil || at.UTC().Format(time.RFC3339Nano) != string(body) {
			return PrivateListRefusedForm
		}
		return ""
	}
	number, state, _ := strings.Cut(string(body), " ")
	revision, err := strconv.ParseInt(number, 10, 64)
	if err != nil || revision <= 0 || strconv.FormatInt(revision, 10) != number || (state != "preparing" && state != "committed") {
		return PrivateListRefusedForm
	}
	return ""
}

func privateListHeaders(block []byte) (string, string) {
	if len(block) == 0 {
		return "", ""
	}
	first, rest, ok := bytes.Cut(block, []byte("\r\n"))
	if !ok || !bytes.Equal(first, []byte("NATS/1.0")) {
		return "", LaneRefusedHeaderBlock
	}
	operation := ""
	for {
		line, next, ok := bytes.Cut(rest, []byte("\r\n"))
		if !ok || bytes.ContainsAny(line, "\r\n") {
			return "", LaneRefusedHeaderBlock
		}
		rest = next
		if len(line) == 0 {
			if len(rest) != 0 {
				return "", LaneRefusedHeaderBlock
			}
			return operation, ""
		}
		name, value, ok := bytes.Cut(line, []byte(":"))
		if !ok || len(name) == 0 {
			return "", LaneRefusedHeaderBlock
		}
		for _, header := range directGetHeaders {
			if bytes.EqualFold(name, []byte(header)) {
				return "", LaneRefusedDirectGet
			}
		}
		if bytes.EqualFold(name, []byte("KV-Operation")) {
			if operation != "" || !bytes.Equal(bytes.TrimLeft(value, " "), []byte("DEL")) {
				return "", PrivateListRefusedForm
			}
			operation = "DEL"
		}
	}
}
