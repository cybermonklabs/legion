package contracts

import (
	"strings"
	"time"
)

const (
	CIOKJob = "ci-ok"
	CIJob   = "ci"
)

func CIVerdictJob(hasCIOK, onlyCI bool) string {
	switch {
	case hasCIOK:
		return CIOKJob
	case onlyCI:
		return CIJob
	default:
		return ""
	}
}

func NamesCIOK(name string) bool {
	return name == CIOKJob || strings.HasPrefix(name, CIOKJob+" (")
}

var CIOKEvidenceEnd = time.Date(2026, time.December, 19, 2, 0, 0, 0, time.UTC)

func CIOKRunProves(started time.Time) bool {
	return !started.IsZero() && started.Before(CIOKEvidenceEnd)
}
