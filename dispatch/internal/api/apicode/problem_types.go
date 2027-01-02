package apicode

import (
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
)

// ProblemType is the entry of one name in the list of problem types, which /api/v2 and the calls
// under /api/internal answer: its code, status, title, type URI (dispatchwire.ProblemType) and
// meaning. Every field is a string: Status is "*" for a code whose status is the call's
// (StatusFromCall).
type ProblemType struct {
	Code    string `json:"code"`
	Status  string `json:"status"`
	Title   string `json:"title"`
	Type    string `json:"type"`
	Meaning string `json:"meaning"`
}

// ProblemTypes is the entry of each name that is InV2, sorted by name, given the (condition,
// code) pairs the /api/v2 rows declare. An entry's meaning is the Meaning of each code of its name
// in turn, each sentence once, then one sentence that names the conditions the pairs declare for
// those codes. The entry of a code that is OnlyInternal says so. The code /api/v1 answers under the
// same name comes first: the others are cases of it, as DocSchemaInternal is of INTERNAL.
func ProblemTypes(refusals []Refusal) []ProblemType {
	conditions := map[string][]string{}
	for _, refusal := range refusals {
		name := refusal.Code.Name()
		if !slices.Contains(conditions[name], refusal.Condition.name) {
			conditions[name] = append(conditions[name], refusal.Condition.name)
		}
	}
	codes := map[string][]Code{}
	var names []string
	for _, code := range All() {
		if !code.InV2() {
			continue
		}
		if _, named := codes[code.Name()]; !named {
			names = append(names, code.Name())
		}
		if code.V1Name() == code.Name() {
			codes[code.Name()] = slices.Insert(codes[code.Name()], 0, code)
		} else {
			codes[code.Name()] = append(codes[code.Name()], code)
		}
	}
	slices.Sort(names)
	items := make([]ProblemType, len(names))
	for index, name := range names {
		first := codes[name][0]
		status := strconv.Itoa(first.Status())
		if first.StatusFromCall() {
			status = "*"
		}
		parts := make([]string, 0, len(codes[name])+1)
		for _, code := range codes[name] {
			parts = append(parts, code.Meaning())
			if code.OnlyInternal() {
				parts = append(parts, "Only a call under /api/internal answers it.")
			}
		}
		if declared := conditions[name]; len(declared) > 0 {
			slices.Sort(declared)
			parts = append(parts, "Routes answer it for: "+strings.Join(declared, "; ")+".")
		}
		items[index] = ProblemType{
			Code: name, Status: status, Title: first.Title(), Type: dispatchwire.ProblemType(name),
			Meaning: joinSentences(parts),
		}
	}
	return items
}

func sentenceStarts(text string) []int {
	if text == "" {
		return nil
	}
	starts := []int{0}
	for index := 0; index+1 < len(text); index++ {
		if strings.IndexByte(".?!", text[index]) >= 0 && text[index+1] == ' ' {
			starts = append(starts, index+2)
		}
	}
	return starts
}

func sentences(text string) []string {
	text = strings.Join(strings.Fields(text), " ")
	starts := sentenceStarts(text)
	found := make([]string, len(starts))
	for index, start := range starts {
		end := len(text)
		if index+1 < len(starts) {
			end = starts[index+1] - 1
		}
		found[index] = text[start:end]
	}
	return found
}

func joinSentences(meanings []string) string {
	var joined []string
	for _, meaning := range meanings {
		for _, sentence := range sentences(meaning) {
			if !slices.Contains(joined, sentence) {
				joined = append(joined, sentence)
			}
		}
	}
	return strings.Join(joined, " ")
}
