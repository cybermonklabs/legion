package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/pgdsn"
)

// openMeasurementDatabase migrates a disposable database on the supplied PostgreSQL server,
// without reading or migrating the database named in the URL. The login must be able to create
// databases and install the Dispatch extensions on that server. Close any additional pools on
// the new database before calling cleanup.
func openMeasurementDatabase(ctx context.Context, databaseURL string) (*store.Store, func() error, error) {
	serverURL, err := url.Parse(databaseURL)
	if err != nil || (serverURL.Scheme != "postgres" && serverURL.Scheme != "postgresql") {
		return nil, nil, errors.New("--database-url must be a PostgreSQL URL for a server on which the command can create a database")
	}
	parameters, err := url.ParseQuery(serverURL.RawQuery)
	if err != nil {
		return nil, nil, errors.New("--database-url has invalid query parameters")
	}
	if err := pgdsn.Refusal("--database-url", databaseURL); err != nil {
		return nil, nil, err
	}
	admin, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, nil, pgdsn.ConnectError("--database-url", databaseURL, err)
	}
	name := "dispatch_measure_" + uuid.NewString()
	identifier := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "create database "+identifier+" template template0 strategy file_copy"); err != nil {
		_ = admin.Close(context.WithoutCancel(ctx))
		return nil, nil, fmt.Errorf("create measurement database %s: %w", name, err)
	}
	var database *store.Store
	cleanup := func() error {
		if database != nil {
			database.Pool.Close()
		}
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		defer admin.Close(end)
		if _, err := admin.Exec(end, "drop database "+identifier); err != nil {
			return fmt.Errorf("drop measurement database %s: %w", name, err)
		}
		return nil
	}
	serverURL.Path, serverURL.RawPath = "/"+name, ""
	parameters.Del("dbname")
	parameters.Del("database")
	serverURL.RawQuery = parameters.Encode()
	database, err = store.Open(ctx, serverURL.String())
	if err != nil {
		return nil, nil, errors.Join(err, cleanup())
	}
	var connectedDatabase string
	if err := database.Pool.QueryRow(ctx, "select current_database()").Scan(&connectedDatabase); err != nil {
		return nil, nil, errors.Join(fmt.Errorf("identify measurement database: %w", err), cleanup())
	}
	if connectedDatabase != name {
		return nil, nil, errors.Join(errors.New("the database URL did not connect to the disposable measurement database"), cleanup())
	}
	if err := database.Migrate(ctx); err != nil {
		return nil, nil, errors.Join(fmt.Errorf("migrate measurement database: %w", err), cleanup())
	}
	// Keep the planner statistics the corpus measured on: an analyze in the middle of a fill
	// would price a partially written corpus. The ordinary search indexes still apply.
	if _, err := database.Pool.Exec(ctx, `
		alter table embeddings set (autovacuum_enabled = false, toast.autovacuum_enabled = false);
		alter table search_items set (autovacuum_enabled = false, toast.autovacuum_enabled = false)
	`); err != nil {
		return nil, nil, errors.Join(fmt.Errorf("configure measurement statistics: %w", err), cleanup())
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		return nil, nil, errors.Join(fmt.Errorf("build measurement search indexes: %w", err), cleanup())
	}
	if _, err := database.RetireIndexes(ctx); err != nil {
		return nil, nil, errors.Join(fmt.Errorf("retire old measurement indexes: %w", err), cleanup())
	}
	return database, cleanup, nil
}

const replayDocumentSettle = 20 * time.Millisecond

func replayPost(ctx context.Context, handler http.Handler, path string, body any) ([]byte, error) {
	request, err := measurementRequest(ctx, http.MethodPost, path, "alice", body)
	if err != nil {
		return nil, err
	}
	response := measureRoute(handler, request)
	if response.Code != http.StatusCreated {
		return nil, fmt.Errorf("status=%d body=%s", response.Code, response.Body.String())
	}
	return response.Body.Bytes(), nil
}

func createReplayProject(ctx context.Context, handler http.Handler, project string) error {
	_, err := replayPost(ctx, handler, "/api/v1/projects", map[string]string{"key": project, "name": project + " project"})
	if err != nil {
		return fmt.Errorf("create project %q: %w", project, err)
	}
	return nil
}

type replayIssueInput struct {
	Project string  `json:"project"`
	Title   string  `json:"title"`
	Spec    string  `json:"spec"`
	Force   bool    `json:"force"`
	Parent  *string `json:"parent,omitempty"`
}

func createReplayIssue(ctx context.Context, database *store.Store, handler http.Handler, key string, number int, input replayIssueInput) error {
	if _, err := database.Pool.Exec(ctx, `update projects set next_number = $2 where key = $1`, input.Project, number); err != nil {
		return fmt.Errorf("number %s: %w", key, err)
	}
	response, err := replayPost(ctx, handler, "/api/v1/issues", input)
	if err != nil {
		return fmt.Errorf("create %s: %w", key, err)
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(response, &created); err != nil {
		return fmt.Errorf("decode created issue %s: %w", key, err)
	}
	if created.Key != key {
		return fmt.Errorf("created %s, want %s", created.Key, key)
	}
	return nil
}

func replayIssueKey(key string) (project string, number int, err error) {
	separator := strings.LastIndexByte(key, '-')
	if separator <= 0 {
		return "", 0, fmt.Errorf("issue key %q has no project and number", key)
	}
	number, err = strconv.Atoi(key[separator+1:])
	if err != nil {
		return "", 0, fmt.Errorf("read the number of %s: %w", key, err)
	}
	return key[:separator], number, nil
}

// corpusOutput keeps the first write error so a failed report cannot exit successfully.
type corpusOutput struct {
	out io.Writer
	err error
}

func (o *corpusOutput) printf(format string, args ...any) {
	if o.err == nil {
		if _, err := fmt.Fprintf(o.out, format+"\n", args...); err != nil {
			o.err = fmt.Errorf("write corpus report: %w", err)
		}
	}
}
