//go:build testhooks

// Command buildsearchresults is the builder of //bazel/postgres:dispatch_search_results_snapshot: it makes Open's
// template on the snapshot's server, and a copy of it that holds the data set of package searchresults.
package main

import (
	"fmt"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/searchresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: buildsearchresults clock | <PostgreSQL socket directory>")
		os.Exit(2)
	}
	argument := os.Args[1]
	if argument == "clock" {
		at, err := storetest.BazelTemplateTime()
		if err != nil {
			fmt.Fprintf(os.Stderr, "buildsearchresults: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(at.Unix())
		return
	}
	// The data set's writer takes a testing.TB, which only package testing makes. It reads os.Args as its own flags.
	os.Args = os.Args[:1]
	testing.Main(func(_, _ string) (bool, error) { return true, nil }, []testing.InternalTest{{
		Name: "TestBuildSearchResults", F: func(t *testing.T) { build(t, argument) },
	}}, nil, nil)
}

func build(t *testing.T, socketDir string) {
	template, err := storetest.BuildBazelTemplate(socketDir)
	if err != nil {
		t.Fatal(err)
	}
	urlOf := func(database string) string {
		server := url.URL{
			Scheme: "postgres", User: url.User("postgres"), Path: "/" + database,
			RawQuery: url.Values{"host": {socketDir}, "sslmode": {"disable"}}.Encode(),
		}
		return server.String()
	}
	admin, err := store.Connect(t.Context(), urlOf("postgres"), "buildsearchresults")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(t.Context())
	onServer := func(statement string) {
		t.Helper()
		if _, err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	name := pgx.Identifier{searchresults.Template}.Sanitize()
	onServer("create database " + name + " template " + pgx.Identifier{template}.Sanitize() + " strategy file_copy")
	onServer("alter database " + name + " set jit = off")
	database, err := store.Open(t.Context(), urlOf(searchresults.Template))
	if err != nil {
		t.Fatal(err)
	}
	searchresults.Write(t, database, searchresults.Embedder())
	database.Pool.Close()
	onServer("alter database " + name + " allow_connections false")
}
