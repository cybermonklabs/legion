package goingkit

import (
	"time"
)

const (
	GoingGrantSignIn = "sign_in"
	GoingGrantIAP    = "iap"
	GoingGrantToken  = "token"
	GoingGrantHeader = "header"
)

type GoingGrant struct {
	Kind       string     `json:"-" dispatch:"private"`
	Login      string     `json:"-" dispatch:"private"`
	Generation *int64     `json:"-" dispatch:"private"`
	Expires    *time.Time `json:"-" dispatch:"private"`
	Token      *string    `json:"-" dispatch:"private"`
}

type RunGrantKey struct{}
