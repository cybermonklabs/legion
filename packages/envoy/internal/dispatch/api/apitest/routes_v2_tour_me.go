//go:build testhooks

package apitest

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
)

func TourMachineLogins(person string) []cipherwire.LauncherCredentialResp {
	issued := time.Now().UTC().Truncate(time.Second)
	service, subject := "legion-daemon", "system:serviceaccount:legion-system:legion-daemon"
	podService, podSubject := "person-pods", "system:serviceaccount:people:"+person
	return []cipherwire.LauncherCredentialResp{
		{
			CredentialID: "tour-person-pod-login", Host: "people/" + person, Service: &podService, Subject: &podSubject,
			Person: &person, IssuedAt: issued, ExpiresAt: issued.Add(time.Hour),
		},
		{
			CredentialID: "tour-service-login", Host: "legion-system/legion-daemon", Service: &service, Subject: &subject,
			IssuedAt: issued, ExpiresAt: issued.Add(time.Hour),
		},
	}
}
