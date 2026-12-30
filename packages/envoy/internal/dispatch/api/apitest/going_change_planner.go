//go:build testhooks

package apitest

import (
	"context"
)

type ScriptedTitles string

func (s ScriptedTitles) Write(context.Context, string, string) (string, int, error) {
	return string(s), 7, nil
}
