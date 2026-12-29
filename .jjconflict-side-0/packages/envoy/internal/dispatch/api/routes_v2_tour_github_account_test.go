package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

const tourPrincipalLogin = "verified-alice"

var tourPrincipal = auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-alice"}

func tourVerifiedPerson() tourCaller { return tourPerson(tourPrincipalLogin) }

type onePrincipalIdentity struct {
	header    identity.HeaderIdentity
	login     string
	principal auth.Principal
}

func (i *onePrincipalIdentity) Login(r *http.Request) (string, error) {
	return i.header.Login(r)
}

func (i *onePrincipalIdentity) Principal(_ *http.Request, email string) (auth.Principal, bool, error) {
	if reader, linked := tourGitHubReaders[email]; linked {
		return reader.principal, true, nil
	}
	if email != i.login {
		return auth.Principal{}, false, nil
	}
	return i.principal, true, nil
}

var _ identity.PrincipalIdentity = (*onePrincipalIdentity)(nil)
