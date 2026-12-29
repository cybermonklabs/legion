//go:build testhooks

package apitest

import (
	"time"
)

type AskedRun struct {
	ID        string    `json:"id"`
	Project   string    `json:"project"`
	Words     string    `json:"words"`
	CreatedAt time.Time `json:"created_at"`
	EndsAt    time.Time `json:"ends_at"`
}
