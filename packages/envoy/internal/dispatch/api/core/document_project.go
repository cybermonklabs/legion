package core

import (
	"github.com/google/uuid"
)

func CanonicalUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}
