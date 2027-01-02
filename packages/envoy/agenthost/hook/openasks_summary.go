package hook

import (
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

// FormatOpenAsksSummary is formatOpenAsksSummary(snapshot, linkBase, {asOf}). An error is one the
// Bun hook crashes with, such as the TypeError of an ask with no owner.
func FormatOpenAsksSummary(snapshot any, linkBase string, asOf *string) (string, error) {
	if summaryNullish(snapshot) {
		return "", summaryNotAnObject(snapshot, "response.count")
	}
	count := summaryGet(snapshot, "count")
	if number, ok := count.(float64); ok && number == 0 {
		return "There are no unanswered asks for this session.\n" +
			"Scope: active open asks you authored on open issues and project documents.", nil
	}
	countText, err := summaryText(count)
	if err != nil {
		return "", err
	}
	noun := "asks"
	if number, ok := count.(float64); ok && number == 1 {
		noun = "ask"
	}
	asks, err := summaryAsks(summaryGet(snapshot, "asks"))
	if err != nil {
		return "", err
	}
	human, err := summaryWaitingOn(asks, "human")
	if err != nil {
		return "", err
	}
	agent, err := summaryWaitingOn(asks, "agent")
	if err != nil {
		return "", err
	}
	var out strings.Builder
	out.WriteString(countText + " unanswered " + noun + " you authored on active issues and project documents.\n\n")
	for _, group := range []struct {
		name string
		asks []hookkit.Object
	}{{"human", human}, {"agent", agent}} {
		if group.name == "agent" {
			out.WriteString("\n\n")
		}
		out.WriteString("Waiting on " + group.name + " (" + strconv.Itoa(len(group.asks)) + "):")
		for _, ask := range group.asks {
			line, err := summaryAskLine(ask, linkBase, asOf)
			if err != nil {
				return "", err
			}
			out.WriteString("\n" + line)
		}
	}
	return out.String(), nil
}

func summaryAsks(value any) ([]any, error) {
	if summaryNullish(value) {
		return nil, nil
	}
	if asks, ok := value.([]any); ok {
		return asks, nil
	}
	const filter = "(response.asks ?? []).filter"
	return nil, &JSError{Class: "TypeError", Message: filter + " is not a function. (In '" + filter +
		`((ask) => ask.waiting_on === "human")', '` + filter + "' is " + summaryDescribe(summaryGet(value, "filter")) + ")"}
}

func summaryWaitingOn(asks []any, side string) ([]hookkit.Object, error) {
	var kept []hookkit.Object
	for _, ask := range asks {
		if summaryNullish(ask) {
			return nil, summaryNotAnObject(ask, "ask.waiting_on")
		}
		if waiting, ok := summaryGet(ask, "waiting_on").(string); ok && waiting == side {
			kept = append(kept, ask.(hookkit.Object))
		}
	}
	return kept, nil
}

func summaryAskLine(ask hookkit.Object, linkBase string, asOf *string) (string, error) {
	priority, hasPriority, err := summaryPriority(ask)
	if err != nil {
		return "", err
	}
	age, err := OpenAskAgeJS(summaryGet(ask, "age_seconds"))
	if err != nil {
		return "", err
	}
	owner, err := OwnerTitle(summaryGet(ask, "owner"))
	if err != nil {
		return "", err
	}
	person := "nobody"
	if named := summaryGet(ask, "waiting_on_person"); !summaryNullish(named) && named != "" {
		if person, err = summaryText(named); err != nil {
			return "", err
		}
	} else if asOf != nil {
		person = "(left out at " + *asOf + ")"
	}
	question, err := summaryText(summaryGet(ask, "question"))
	if err != nil {
		return "", err
	}
	link, err := LinkForJS(summaryGet(ask, "ref"), linkBase)
	if err != nil {
		return "", err
	}
	if hasPriority {
		priority += " · "
	}
	return "- " + age + " · " + priority + owner + " · asked of " + person + " · " + question + " · " + link, nil
}

func summaryPriority(ask hookkit.Object) (string, bool, error) {
	resolved := summaryGet(ask, "resolved_priority")
	if resolved == hookkit.Undefined {
		priority := summaryGet(ask, "priority")
		if priority == nil {
			return "", false, nil
		}
		text, err := summaryText(priority)
		return "P" + text, err == nil, err
	}
	if resolved == nil {
		return "", false, nil
	}
	text, err := summaryText(resolved)
	if err != nil {
		return "", false, err
	}
	from := summaryGet(ask, "priority_from")
	if summaryNullish(from) {
		return "P" + text, true, nil
	}
	fromText, err := summaryText(from)
	if err != nil {
		return "", false, err
	}
	return "P" + text + " (from " + fromText + ")", true, nil
}

// OpenAskAge is openAskAge(seconds) for a value whose conversion to a number cannot throw, such as a
// number; where JavaScript throws (OpenAskAgeJS gives that throw), it gives "".
func OpenAskAge(seconds any) string {
	text, _ := OpenAskAgeJS(seconds)
	return text
}

// OpenAskAgeJS is openAskAge(seconds), with the TypeError JavaScript throws when it cannot turn
// seconds into a number (an object that has a toString property of its own).
func OpenAskAgeJS(seconds any) (string, error) {
	number, err := summaryNumber(seconds)
	if err != nil {
		return "", err
	}
	whole := math.Max(0, math.Floor(number))
	if whole < 60 {
		return hookkit.FormatJSNumber(whole) + "s", nil
	}
	minutes := math.Floor(whole / 60)
	if minutes < 60 {
		return hookkit.FormatJSNumber(minutes) + "m" + summaryRest(math.Mod(whole, 60), "s"), nil
	}
	hours := math.Floor(minutes / 60)
	if hours < 24 {
		return hookkit.FormatJSNumber(hours) + "h" + summaryRest(math.Mod(minutes, 60), "m"), nil
	}
	days := math.Floor(hours / 24)
	return hookkit.FormatJSNumber(days) + "d" + summaryRest(math.Mod(hours, 24), "h"), nil
}

func summaryRest(rest float64, unit string) string {
	if rest == 0 {
		return ""
	}
	return " " + hookkit.FormatJSNumber(rest) + unit
}

// OwnerTitle is ownerTitle(owner); the error is the TypeError of an owner that is null or undefined,
// or of an issue or document that is null.
func OwnerTitle(owner any) (string, error) {
	if summaryNullish(owner) {
		return "", &JSError{Class: "TypeError", Message: "Cannot destructure property 'issue' from null or undefined value"}
	}
	issue, document := summaryGet(owner, "issue"), summaryGet(owner, "document")
	if issue != hookkit.Undefined {
		return summaryJoin(issue, "issue", "key", ": ", "title")
	}
	if document != hookkit.Undefined {
		return summaryJoin(document, "document", "project", " / ", "name")
	}
	return "", nil
}

func summaryJoin(value any, name, first, between, second string) (string, error) {
	if value == nil {
		return "", summaryNotAnObject(value, name+"."+first)
	}
	head, err := summaryText(summaryGet(value, first))
	if err != nil {
		return "", err
	}
	tail, err := summaryText(summaryGet(value, second))
	if err != nil {
		return "", err
	}
	return head + between + tail, nil
}

func summaryNullish(value any) bool { return value == nil || value == hookkit.Undefined }

func summaryGet(value any, key string) any {
	object, ok := value.(hookkit.Object)
	if !ok {
		return hookkit.Undefined
	}
	if property, ok := object.Get(key); ok {
		return property
	}
	return hookkit.Undefined
}

func summaryNotAnObject(value any, expression string) error {
	name := "null"
	if value == hookkit.Undefined {
		name = "undefined"
	}
	return &JSError{Class: "TypeError", Message: name + " is not an object (evaluating '" + expression + "')"}
}

var summaryNoDefault = &JSError{Class: "TypeError", Message: "No default value"}

func summaryText(value any) (string, error) {
	switch v := value.(type) {
	case nil:
		return "null", nil
	case string:
		return v, nil
	case float64:
		return hookkit.FormatJSNumber(v), nil
	case bool:
		return strconv.FormatBool(v), nil
	case hookkit.Object:
		if _, own := v.Get("toString"); own {
			return "", summaryNoDefault
		}
		return "[object Object]", nil
	case []any:
		parts := make([]string, len(v))
		for i, item := range v {
			if summaryNullish(item) {
				continue
			}
			part, err := summaryText(item)
			if err != nil {
				return "", err
			}
			parts[i] = part
		}
		return strings.Join(parts, ","), nil
	}
	return "undefined", nil
}

func summaryNumber(value any) (float64, error) {
	switch v := value.(type) {
	case nil:
		return 0, nil
	case float64:
		return v, nil
	case bool:
		if v {
			return 1, nil
		}
		return 0, nil
	case string:
		return summaryStringNumber(v), nil
	case hookkit.Object, []any:
		text, err := summaryText(v)
		if err != nil {
			return math.NaN(), err
		}
		return summaryStringNumber(text), nil
	}
	return math.NaN(), nil
}

var summaryDecimal = regexp.MustCompile(`^[+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

func summaryStringNumber(text string) float64 {
	text = hookkit.TrimJS(text)
	switch text {
	case "":
		return 0
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if len(text) > 2 && text[0] == '0' {
		base := 0
		switch text[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			return summaryRadixNumber(text[2:], base)
		}
	}
	if !summaryDecimal.MatchString(text) {
		return math.NaN()
	}
	number, _ := strconv.ParseFloat(text, 64)
	return number
}

func summaryRadixNumber(digits string, base int) float64 {
	for _, digit := range digits {
		if _, err := strconv.ParseUint(string(digit), base, 8); err != nil {
			return math.NaN()
		}
	}
	whole, _ := new(big.Int).SetString(digits, base)
	number, _ := new(big.Float).SetInt(whole).Float64()
	return number
}

func summaryDescribe(value any) string {
	switch v := value.(type) {
	case string:
		return `"` + v + `"`
	case hookkit.Object:
		return "an instance of Object"
	case []any:
		return "an instance of Array"
	}
	text, _ := summaryText(value)
	return text
}
