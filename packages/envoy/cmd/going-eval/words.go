package main

import (
	"github.com/sjawhar/envoy/going/eval"
)

func typedWords(task eval.Task, check answerCheck) string {
	if check.Words != "" {
		return check.Words
	}
	return task.Words
}
