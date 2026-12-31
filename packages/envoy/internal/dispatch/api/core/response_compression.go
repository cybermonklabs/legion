package core

import (
	"compress/gzip"
	"io"

	"net/http"
	"strconv"
	"strings"
	"sync"
)

const (
	CompressedEncoding  = "gzip"
	CompressibleMinimum = 1024
)

func CompressibleAnswer(header http.Header) bool {
	if header.Get("Content-Encoding") != "" {
		return false
	}
	mediaType, _, _ := strings.Cut(header.Get("Content-Type"), ";")
	mediaType = strings.TrimSpace(mediaType)
	return strings.EqualFold(mediaType, "application/json") ||
		(len(mediaType) > len("+json") && strings.EqualFold(mediaType[len(mediaType)-len("+json"):], "+json"))
}

func AcceptsEncoding(header, coding string) bool {
	if header == "" {
		return false
	}
	wildcard := false
	for rest := header; rest != ""; {
		var field string
		field, rest, _ = strings.Cut(rest, ",")
		name, parameters, _ := strings.Cut(field, ";")
		name = strings.TrimSpace(name)
		switch {
		case strings.EqualFold(name, coding):
			return !refusedWeight(parameters)
		case name == "*":
			wildcard = !refusedWeight(parameters)
		}
	}
	return wildcard
}

func refusedWeight(parameters string) bool {
	for rest := parameters; rest != ""; {
		var parameter string
		parameter, rest, _ = strings.Cut(rest, ";")
		name, value, found := strings.Cut(parameter, "=")
		if !found || !strings.EqualFold(strings.TrimSpace(name), "q") {
			continue
		}
		weight, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		return err == nil && weight <= 0
	}
	return false
}

const answerCompressionLevel = gzip.BestSpeed

var gzipWriters = sync.Pool{New: func() any {
	writer, _ := gzip.NewWriterLevel(io.Discard, answerCompressionLevel)
	return writer
}}

func AcquireGzip(w io.Writer) *gzip.Writer {
	writer := gzipWriters.Get().(*gzip.Writer)
	writer.Reset(w)
	return writer
}

func ReleaseGzip(writer *gzip.Writer) {
	writer.Reset(io.Discard)
	gzipWriters.Put(writer)
}

func AnswerNamesNoType(header http.Header, status int) bool {
	if status == http.StatusNoContent || status == http.StatusNotModified {
		return false
	}
	return header.Get("Content-Type") == ""
}

type WriteOnly struct{ io.Writer }
