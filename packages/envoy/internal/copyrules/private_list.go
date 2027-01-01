package copyrules

import (
	"bytes"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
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

func privateListHeaders(block []byte) (operation, refusal string) {
	if len(block) == 0 {
		return "", ""
	}
	lines, whole := HeaderLines(block)
	if !whole {
		return "", LaneRefusedHeaderBlock
	}
	for _, line := range lines {
		if len(line.Name) == 0 {
			return "", LaneRefusedHeaderBlock
		}
		if slices.ContainsFunc(directGetHeaders[:], func(name string) bool { return bytes.EqualFold(line.Name, []byte(name)) }) {
			return "", LaneRefusedDirectGet
		}
		if bytes.EqualFold(line.Name, []byte("KV-Operation")) {
			if operation != "" || !bytes.Equal(bytes.TrimLeft(line.Value, " "), []byte("DEL")) {
				return "", PrivateListRefusedForm
			}
			operation = "DEL"
		}
	}
	return operation, ""
}
