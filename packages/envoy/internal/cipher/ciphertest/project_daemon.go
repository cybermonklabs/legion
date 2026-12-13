package ciphertest

import (
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// ProjectDaemonAccount is the ServiceAccount project's Legion daemon logs in with, and the one its
// BROKER_EXCHANGE_ACCOUNTS entry lists: the entry names the project and fixes
// legion-daemon:<project>, which is how the broker knows the account is that project's daemon.
func ProjectDaemonAccount(project string) string {
	return oauthwire.AccountSubjectPrefix + "legion-system:legion-" + strings.ToLower(project) + "-daemon"
}
