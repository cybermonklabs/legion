//go:build testhooks

package apitest

import (
	"fmt"
	"strconv"
)

type StoredSideQuestion struct {
	Writer, Question, Answer *string
	Owed                     bool
}

func (stored StoredSideQuestion) String() string {
	shown := func(value *string) string {
		if value == nil {
			return "null"
		}
		return strconv.Quote(*value)
	}
	return fmt.Sprintf("writer=%s question=%s answer=%s owed=%t",
		shown(stored.Writer), shown(stored.Question), shown(stored.Answer), stored.Owed)
}

func (stored StoredSideQuestion) Asks(writer, question string) bool {
	return stored.Writer != nil && *stored.Writer == writer && stored.Question != nil && *stored.Question == question &&
		stored.Answer == nil
}

func (stored StoredSideQuestion) Cleared() bool {
	return stored.Writer == nil && stored.Question == nil && stored.Answer == nil
}
