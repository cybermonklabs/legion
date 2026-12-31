package eventstore_test

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/eventstore"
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
	var profiles []string
	for _, profile := range child(t, root, "profiles").Nodes {
		for _, setting := range profile.Nodes {
			if setting.XMLName.Local == "s3_allow_server_credentials_in_user_queries" && setting.Text == "1" {
				profiles = append(profiles, profile.XMLName.Local)
			}
		}
	}
	require.Len(t, profiles, 1, "one profile allows backup queries to use the server's storage credentials")
	client := parseXML(t, eventstore.BackupClientXML("backupPassword0"))
	user := child(t, root, "users", child(t, client, "user").Text)
	require.Equal(t, "ec313ba475a94c3afef9ae6a5bf4d342cbe888dd1f57c52b7ae712cd9ffa5553", child(t, user, "password_sha256_hex").Text)
	require.Equal(t, profiles[0], child(t, user, "profile").Text)
}

func TestTheBackupLoginWritesUnderThePrefixAlone(t *testing.T) {
	t.Parallel()
	document := parseXML(t, eventstore.LocalBackupUsersXML(testBackupURL))
	grants := child(t, document, "users", eventstore.BackupUser, "grants").texts()
	var patterns []*regexp.Regexp
	for _, grant := range grants {
		match := regexp.MustCompile(`^GRANT WRITE ON S3\('(.*)'\)$`).FindStringSubmatch(grant)
		if match != nil {
			patterns = append(patterns, regexp.MustCompile("^(?:"+match[1]+")$"))
		}
	}
	require.NotEmpty(t, patterns, "the host backup login must be able to write an archive")
	for url, allowed := range map[string]bool{
		testBackupURL + "20261222T032500Z.tar":                         true,
		"https://storage.googleapis.com/example-backups/eventsX/a.tar": false,
		"https://storage.googleapis.com/example-backups/other/a.tar":   false,
		"https://storage.googleapis.com/example-backupsX/events/a.tar": false,
		"https://storage.googleapis.comX/example-backups/events/a.tar": false,
		"https://storage-googleapis.com/example-backups/events/a.tar":  false,
	} {
		got := false
		for _, pattern := range patterns {
			got = got || pattern.MatchString(url)
		}
		require.Equal(t, allowed, got, url)
	}
}
