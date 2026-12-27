package api

import (
	"regexp"
	"strings"
)

const experimentIDRule = `^[a-z][a-z0-9-]{1,29}$`

var experimentIDPattern = regexp.MustCompile(experimentIDRule)

const experimentNoID = "the label is not " + experimentLabelPrefix + "<id> with an id that matches LINUX-3995's rule " +
	experimentIDRule + ", so it names no experiment"

func experimentOfLabel(label string) (id string, ok bool) {
	id, prefixed := strings.CutPrefix(label, experimentLabelPrefix)
	if !prefixed || !experimentIDPattern.MatchString(id) {
		return "", false
	}
	return id, true
}
