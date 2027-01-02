package ompsessions

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"cloud.google.com/go/cloudsqlconn/instance"
)

type StoreKind string

const (
	StoreVolume      StoreKind = "pvc"
	StorePostgres    StoreKind = "postgres"
	StoreCloudSQLIAM StoreKind = "cloudsql-iam"
	StoreRDSIAM      StoreKind = "rds-iam"
)

type Store struct {
	Kind      StoreKind
	DSNSecret string
	Database  Database
}

type Database struct {
	Instance, Name, User      string
	ImpersonateServiceAccount string
	WriterAudience            string
	Host, Region, CAFile      string
	Port                      uint16
}

func ValidInstance(name string) bool {
	if strings.ContainsFunc(name, unicode.IsSpace) {
		return false
	}
	c, err := instance.ParseConnName(name)
	return err == nil && c.Project()+":"+c.Region()+":"+c.Name() == name
}

var serviceAccountEmail = regexp.MustCompile(`^[a-z0-9-]+@[a-z0-9-]+(\.[a-z0-9-]+)*\.gserviceaccount\.com$`)

func ServiceAccountLogin(email string) (login string, ok bool) {
	if !serviceAccountEmail.MatchString(email) {
		return "", false
	}
	return strings.TrimSuffix(email, ".gserviceaccount.com"), true
}

var writerAudience = regexp.MustCompile(`^//iam\.googleapis\.com/projects/[0-9]+/locations/global/workloadIdentityPools/([a-z0-9-]{4,32})/providers/([a-z0-9-]{4,32})$`)

const WriterAudienceForm = "//iam.googleapis.com/projects/<project number>/locations/global/workloadIdentityPools/<pool id>/providers/<provider id>," +
	" each id 4 to 32 characters of a-z, 0-9 and - that does not start with gcp-"

func ValidWriterAudience(audience string) bool {
	_, _, valid := WriterAudienceIDs(audience)
	return valid
}

func WriterAudienceIDs(audience string) (pool, provider string, valid bool) {
	ids := writerAudience.FindStringSubmatch(audience)
	if ids == nil || strings.HasPrefix(ids[1], "gcp-") || strings.HasPrefix(ids[2], "gcp-") {
		return "", "", false
	}
	return ids[1], ids[2], true
}

func (k StoreKind) InDatabase() bool {
	return k == StorePostgres || k == StoreCloudSQLIAM || k == StoreRDSIAM
}

func (s Store) InDatabase() bool { return s.Kind.InDatabase() }

func (s Store) DSNSecretKey() string {
	if s.Kind != StorePostgres {
		return ""
	}
	return s.DSNSecret
}

const socketPort = "5432"

const SocketName = ".s.PGSQL." + socketPort

const DSNFileName = "OMP_SESSION_SQL_DSN"

type Endpoint struct{ SocketDir, Database, User string }

func (e Endpoint) Socket() string { return e.SocketDir + "/" + SocketName }

// URL is the address of the socket, for the launcher and for Oh My Pi. It names the port, so PGPORT cannot choose
// another socket file, and sslnegotiation, so PGSSLNEGOTIATION=direct does not make Oh My Pi refuse sslmode=disable.
func (e Endpoint) URL() string {
	u := url.URL{Scheme: "postgres", User: url.User(e.User), Host: "localhost", Path: "/" + e.Database}
	query := url.Values{"host": {e.SocketDir}, "port": {socketPort}, "sslmode": {"disable"}, "sslnegotiation": {"postgres"}}
	u.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	return u.String()
}
