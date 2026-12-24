package specgraph

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
)

func (s Statement) Digest() string {
	return digest("requirement", s.ID, string(s.Kind), s.Parent, recordList(s.Serves), recordList(s.About), s.Text)
}

func (c Check) Digest() string {
	var test Test
	if c.Test != nil {
		test = *c.Test
	}
	limit := ""
	if c.TimeLimit != 0 {
		limit = c.TimeLimit.String()
	}
	return digest("check", c.ID, c.Serves, string(c.Subject), string(c.Procedure), test.Runner, test.Selector, test.Job, limit,
		c.Claim, c.ProcedureText, c.FailingExample)
}

func (c Component) Digest() string {
	kind := ""
	if c.Interface {
		kind = "interface"
	}
	return digest("component", c.ID, c.Name, kind, c.Parent, recordList(c.Joins), c.Purpose)
}

func (t Term) Digest() string {
	return digest("term", t.ID, t.Name, t.Definition)
}

func recordList(list []string) string {
	return strings.Join(slices.Sorted(slices.Values(list)), " ")
}

func digest(fields ...string) string {
	h := sha256.New()
	for _, field := range fields {
		h.Write(strconv.AppendInt(nil, int64(len(field)), 10))
		h.Write([]byte{':'})
		h.Write([]byte(field))
	}
	return hex.EncodeToString(h.Sum(nil))
}
