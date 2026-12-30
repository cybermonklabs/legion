//go:build testhooks

package apitest

import (
	"fmt"
	"regexp"
)

type SpeedWork struct {
	Name     string
	Nodes    int
	Walks    int
	Answered float64
	Rows     float64
	Buffers  float64
}

func (w SpeedWork) String() string {
	return fmt.Sprintf("%s: %.0f rows and %.0f buffer accesses over %d plan nodes", w.Name, w.Rows, w.Buffers, w.Nodes)
}

type SpeedStatement struct {
	Sent      string
	Sql       string
	Arguments []any
}

var TransactionEdge = regexp.MustCompile(`(?i)^\s*(begin|commit|rollback)\b`)

func CursorQuery(sent string) string {
	if query, ok := SplitCursorDeclare(sent); ok {
		return query
	}
	return sent
}
