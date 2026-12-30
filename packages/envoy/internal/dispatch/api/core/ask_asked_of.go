package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func AskedOfRefusal(named string) error {
	if named == "" {
		return Errorf(apicode.InvalidAsk, "asked_of must be a person's email")
	}
	return nil
}

func HandOnRefusal(ask model.Ask) error {
	if ask.State != "open" {
		return Errorf(apicode.AskNotOpen, "only open asks may be handed to another person")
	}
	return nil
}
