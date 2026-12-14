// Package promtext writes the Prometheus text exposition format, version 0.0.4: the series a
// daemon route serves, each family with its help, its type and its samples. The daemon module
// carries no metrics library, and what it serves is a handful of gauges and counters read at
// scrape time, so this writes them and keeps nothing.
package promtext

import (
	"bufio"
	"io"
	"math"
	"strconv"
	"strings"
)

// ContentType is the content type of a body Write writes.
const ContentType = "text/plain; version=0.0.4; charset=utf-8"

// Type is a family's metric type.
type Type string

const (
	Gauge   Type = "gauge"
	Counter Type = "counter"
)

// Family is one metric: its name, its help line, its type and its samples. A family with no
// sample is written with its help and type lines alone.
type Family struct {
	Name    string
	Help    string
	Type    Type
	Samples []Sample
}

// Sample is one series of a family: its labels, in the order given, and its value.
type Sample struct {
	Labels []Label
	Value  float64
}

// Label is one label of a sample.
type Label struct{ Name, Value string }

// Write writes families to w in the order given.
func Write(w io.Writer, families []Family) error {
	out := bufio.NewWriter(w)
	for _, family := range families {
		out.WriteString("# HELP " + family.Name + " " + helpEscaper.Replace(family.Help) + "\n")
		out.WriteString("# TYPE " + family.Name + " " + string(family.Type) + "\n")
		for _, sample := range family.Samples {
			out.WriteString(family.Name)
			if len(sample.Labels) > 0 {
				out.WriteByte('{')
				for i, label := range sample.Labels {
					if i > 0 {
						out.WriteByte(',')
					}
					out.WriteString(label.Name + `="` + valueEscaper.Replace(label.Value) + `"`)
				}
				out.WriteByte('}')
			}
			out.WriteString(" " + formatValue(sample.Value) + "\n")
		}
	}
	return out.Flush()
}

// The format escapes a backslash and a line feed in a help line, and those and a double quote in
// a label value.
var (
	helpEscaper  = strings.NewReplacer(`\`, `\\`, "\n", `\n`)
	valueEscaper = strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`)
)

func formatValue(v float64) string {
	switch {
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case math.IsNaN(v):
		return "NaN"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
