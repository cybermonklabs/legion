//go:build testhooks

package apitest

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githuboauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
)

type OnePrincipalIdentity struct {
	Header         identity.HeaderIdentity
	LoginField     string
	PrincipalField auth.Principal
}

func (i *OnePrincipalIdentity) Login(r *http.Request) (string, error) {
	return i.Header.Login(r)
}

func (i *OnePrincipalIdentity) Principal(_ *http.Request, email string) (auth.Principal, bool, error) {
	if reader, linked := TourGitHubReaders[email]; linked {
		return reader.Principal, true, nil
	}
	if email != i.LoginField {
		return auth.Principal{}, false, nil
	}
	return i.PrincipalField, true, nil
}

const (
	TourGitHubGranted = "github-granted"
	TourGitHubRefused = "github-refused"
)

var TourGitHubReaders = map[string]struct {
	Principal auth.Principal
	User      githuboauth.User
	Token     string
}{
	TourGitHubGranted: {auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-github-granted"},
		githuboauth.User{ID: 7101, Login: "granted-on-github"}, "throwaway_granted"},
	TourGitHubRefused: {auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-github-refused"},
		githuboauth.User{ID: 7102, Login: "refused-on-github"}, "throwaway_refused"},
}
