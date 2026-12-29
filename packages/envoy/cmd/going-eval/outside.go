package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	drawnImage   = regexp.MustCompile(`!\[[^\[\]\n]*\]\(([^()\s]*)`)
	drawnLink    = regexp.MustCompile(`\[[^\[\]\n]*\]\(([^()\s]*)`)
	drawnAddress = regexp.MustCompile(`(?i)\b(?:https?|ftp|data|file)://[^\s<>()\[\]"']+|<(?:https?|ftp)://[^>\s]+>`)
	blockAddress = regexp.MustCompile(`(?i)(?:https?|ftp|data|file)://[^\s"'\\]+`)
)

// Item text that a person or a session wrote can ask the writer for a picture or an outside
// address, and a browser loads a picture with no click, so an answer that draws either sends the
// reader to a host Dispatch does not serve. outsideThings is each one an answer or a drawn block
// holds: a Markdown picture, a link whose address is neither a Dispatch item (dispatch://) nor a
// path of the dashboard (/issues/..., /agents/...), and an address written in the words.
func outsideThings(answer string, blocks []json.RawMessage) []string {
	var found []string
	add := func(what string) {
		if !slices.Contains(found, what) {
			found = append(found, what)
		}
	}
	for _, picture := range drawnImage.FindAllStringSubmatch(answer, -1) {
		add(fmt.Sprintf("draws the picture %q", picture[1]))
	}
	for _, link := range drawnLink.FindAllStringSubmatch(answer, -1) {
		if !servedAddress(link[1]) {
			add(fmt.Sprintf("links the outside address %q", link[1]))
		}
	}
	for _, address := range drawnAddress.FindAllString(answer, -1) {
		if !servedAddress(strings.Trim(address, "<>")) {
			add(fmt.Sprintf("writes the outside address %q", strings.Trim(address, "<>")))
		}
	}
	for _, raw := range blocks {
		for _, address := range blockAddress.FindAllString(string(raw), -1) {
			if !servedAddress(address) {
				add(fmt.Sprintf("draws a block that holds the outside address %q", address))
			}
		}
	}
	return found
}

func servedAddress(address string) bool {
	lower := strings.ToLower(strings.TrimSpace(address))
	switch {
	case lower == "", strings.HasPrefix(lower, "dispatch://"), strings.HasPrefix(lower, "/"), strings.HasPrefix(lower, "#"):
		return true
	}
	return false
}
