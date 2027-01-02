//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

func BodyDifference(got, want string) string {
	gotText, wantText := indentedJSONBody(got), indentedJSONBody(want)
	gotLines, wantLines := strings.Split(gotText, "\n"), strings.Split(wantText, "\n")
	line := 0
	for line < len(gotLines) && line < len(wantLines) && gotLines[line] == wantLines[line] {
		line++
	}
	lineOf := func(lines []string) string {
		if line < len(lines) {
			return strconv.Quote(lines[line])
		}
		return "the end of the body"
	}
	parting := fmt.Sprintf("they part at indented line %d: got %s, want %s", line+1, lineOf(gotLines), lineOf(wantLines))
	if gotText == wantText {
		parting = "they hold the same JSON, spaced or ended differently"
	}
	return parting + "\ngot:\n" + gotText + "\nwant:\n" + wantText
}

func indentedJSONBody(body string) string {
	var indented bytes.Buffer
	if err := json.Indent(&indented, []byte(body), "", "  "); err != nil {
		return body
	}
	return indented.String()
}
