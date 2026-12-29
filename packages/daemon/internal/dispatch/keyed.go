package dispatch

import (
	"errors"
	"net/http"
	"strconv"
)

type AcceptanceWrite struct {
	Key      string
	Issue    string
	Status   string
	Sequence int64
}

func statusWriteKey(writeID string, readSeq int64, keyRound int) string {
	return "legion:status-write:" + writeID + ":" + strconv.FormatInt(readSeq, 10) + ":" + strconv.Itoa(keyRound)
}

type Verdict int

const (
	Unsettled Verdict = iota
	Landed
	Refused
	Committed
)

func KeyedVerdict(status int, code string, echoed, replayed bool) Verdict {
	switch {
	case status == 0:
		return Unsettled
	case status/100 == 2:
		if echoed {
			return Landed
		}
		return Unsettled
	case status/100 == 3:
		return Unsettled
	case status == http.StatusUnauthorized:
		return Unsettled
	case retriesUnderKey(status, code):
		return Unsettled
	case !echoed:
		return Unsettled
	case code == IdempotencyKeyCommitted:
		return Committed
	case replayed:
		return Refused
	case !storedKeyAnswer(status, code):
		return Unsettled
	case code == IdempotencyKeyReused:
		return Refused
	case code == IdempotencyKeyInFlight:
		return Unsettled
	default:
		return Refused
	}
}

func retriesUnderKey(status int, code string) bool {
	if status == http.StatusServiceUnavailable && code == CheckStatesUnsettled {
		return false
	}
	return status >= 500 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests ||
		status == http.StatusConflict && code == IdempotencyKeyInFlight
}

func storedKeyAnswer(status int, code string) bool {
	if status == http.StatusConflict && code == StaleEpochCode {
		return false
	}
	return storedKeyStatus(status) || status == http.StatusServiceUnavailable && code == CheckStatesUnsettled
}

func storedKeyStatus(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusUnauthorized &&
		status != http.StatusRequestTimeout && status != http.StatusTooManyRequests
}

func VerdictOf(err error) Verdict {
	if err == nil {
		return Landed
	}
	var answer *Error
	if !errors.As(err, &answer) {
		return Unsettled
	}
	return KeyedVerdict(answer.Status, answer.Code, answer.Echoed, answer.Replayed)
}

func Unlanded(err error) bool {
	var refusal *Error
	return Kept(err) || (errors.As(err, &refusal) && refusal.Code != "" && storedKeyStatus(refusal.Status))
}
