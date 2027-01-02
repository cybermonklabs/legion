package eventstore_test

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/eventstore"
)

const testBackupURL = "https://storage.googleapis.com/example-backups/events/"

func TestTheBackupsFilesMatchTheirGoldens(t *testing.T) {
	t.Parallel()
	require.Equal(t, readGolden(t, "config.d-backup.xml.golden"), eventstore.BackupEndpointXML(testBackupURL, "<http_client>gcp_oauth</http_client>"))
	require.Equal(t, readGolden(t, "users.d-backup.xml.golden"), eventstore.BackupUsersXML("backupPassword0", testBackupURL))
	require.Equal(t, readGolden(t, "backup.sh.golden"), eventstore.BackupScript())
}

func TestBackupUsersXMLHoldsTheLoginAndItsProfile(t *testing.T) {
	t.Parallel()
	document := eventstore.BackupUsersXML("backupPassword0", testBackupURL)
	require.NotContains(t, document, "backupPassword0", "the file holds no password")
	root := parseXML(t, document)
	profile := child(t, root, "profiles", eventstore.BackupProfile)
	require.Equal(t, "1", child(t, profile, "s3_allow_server_credentials_in_user_queries").Text)
	user := child(t, root, "users", eventstore.BackupUser)
	require.Equal(t, eventstore.PasswordDigest("backupPassword0"), child(t, user, "password_sha256_hex").Text)
	require.Equal(t, eventstore.BackupProfile, child(t, user, "profile").Text)
	require.Equal(t, eventstore.BackupGrants(testBackupURL), child(t, user, "grants").texts())
}

func TestTheBackupLoginWritesUnderThePrefixAlone(t *testing.T) {
	t.Parallel()
	grants := eventstore.BackupGrants(testBackupURL)
	require.Equal(t, []string{"GRANT BACKUP ON events.*", "GRANT BACKUP ON system.roles"}, grants[:2])
	filter := regexp.MustCompile(`^GRANT WRITE ON S3\('(.*)'\)$`).FindStringSubmatch(grants[2])
	require.NotNil(t, filter, grants[2])
	pattern := regexp.MustCompile("^(?:" + filter[1] + ")$")
	for url, allowed := range map[string]bool{
		testBackupURL + "20261222T032500Z.tar":                         true,
		"https://storage.googleapis.com/example-backups/eventsX/a.tar": false,
		"https://storage.googleapis.com/example-backups/other/a.tar":   false,
		"https://storage.googleapis.com/example-backupsX/events/a.tar": false,
		"https://storage.googleapis.comX/example-backups/events/a.tar": false,
		"https://storage-googleapis.com/example-backups/events/a.tar":  false,
	} {
		require.Equal(t, allowed, pattern.MatchString(url), url)
	}
}
