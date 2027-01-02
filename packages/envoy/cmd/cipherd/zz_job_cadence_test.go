//go:build unix

package main

import (
	"math/rand/v2"
	"time"
)

const (
	clientBeatEvery = 90 * time.Second
	clientTries     = 2
)

func clientTryAgain() time.Duration { return 125*time.Millisecond + rand.N(125*time.Millisecond) }

func clientExtraPass() time.Duration { return 20*time.Second + rand.N(20*time.Second) }
