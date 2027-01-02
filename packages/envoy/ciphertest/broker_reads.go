package ciphertest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
)

type UnreadableKeySetAnswers = unreadablekeysettest.Answers

func ReadUnreadableKeySet(t testing.TB) UnreadableKeySetAnswers { return unreadablekeysettest.Read(t) }
