package singlenode

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/pgdsn"
)

const (
	superuserName  = "postgres"
	brokerUser     = "broker"
	brokerDatabase = "broker"
	addressSetting = "--address"
)

func databaseCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("envoy-infra single-node database", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	address := fs.String("address", "", "")
	broker := fs.String("broker-database", "", "")
	wait := fs.Duration("wait", 2*time.Minute, "")
	usage := func(problem string) int {
		_, _ = fmt.Fprintf(stderr, "envoy-infra single-node database: %s\n%s", problem, usageText)
		return 2
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stderr, usageText)
			return 0
		}
		return usage(err.Error())
	}
	if fs.NArg() > 0 || *address == "" || *broker == "" || *wait < 0 {
		return usage("--address and --broker-database are required, and --wait is 0 or more")
	}
	if err := pgdsn.Refusal(addressSetting, *address); err != nil {
		return usage(err.Error())
	}
	if pgdsn.URLHasPassword(*address) {
		return usage("--address holds a password; name a password file with passfile=<path> instead")
	}
	fail := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "envoy-infra single-node database: %v\n", err)
		return 1
	}
	password, err := readPassword(filepath.Join(*broker, "pgpass"))
	if err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *wait+time.Minute)
	defer cancel()
	conn, err := connect(ctx, *address, *wait, stdout)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if err := apply(ctx, conn, brokerUser, brokerDatabase, password, stdout); err != nil {
		return fail(err)
	}
	return 0
}

func readPassword(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	match := pgpassShape.FindSubmatch(raw)
	if match == nil {
		return "", fmt.Errorf("%s is not %s", path, pgpassForm)
	}
	return string(match[1]), nil
}

func connect(ctx context.Context, address string, wait time.Duration, log io.Writer) (*pgx.Conn, error) {
	deadline := time.Now().Add(wait)
	for {
		conn, err := pgx.Connect(ctx, address)
		if err == nil {
			return conn, nil
		}
		if time.Now().After(deadline) {
			return nil, pgdsn.ConnectError(addressSetting, address, err)
		}
		fmt.Fprintf(log, "Postgres does not answer yet; trying again in a second\n")
		select {
		case <-ctx.Done():
			return nil, pgdsn.ConnectError(addressSetting, address, err)
		case <-time.After(time.Second):
		}
	}
}

func apply(ctx context.Context, conn *pgx.Conn, user, database, password string, log io.Writer) error {
	exec := func(statement string) error {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", strings.SplitN(statement, " PASSWORD ", 2)[0], err)
		}
		return nil
	}
	exists := func(query, name string) (bool, error) {
		var found bool
		err := conn.QueryRow(ctx, "SELECT EXISTS ("+query+")", name).Scan(&found)
		return found, err
	}
	verifier, err := scramVerifier(password, derivedSalt(password))
	if err != nil {
		return err
	}
	found, err := exists("SELECT FROM pg_roles WHERE rolname = $1", user)
	if err != nil {
		return err
	}
	if !found {
		if err := exec("CREATE ROLE " + ident(user)); err != nil {
			return err
		}
		fmt.Fprintf(log, "made the role %s\n", user)
	}
	if err := exec("ALTER ROLE " + ident(user) + " LOGIN PASSWORD " + literal(verifier)); err != nil {
		return err
	}
	found, err = exists("SELECT FROM pg_database WHERE datname = $1", database)
	if err != nil {
		return err
	}
	if !found {
		if err := exec("CREATE DATABASE " + ident(database) + " OWNER " + ident(user)); err != nil {
			return err
		}
		fmt.Fprintf(log, "made the database %s\n", database)
	} else if err := exec("ALTER DATABASE " + ident(database) + " OWNER TO " + ident(user)); err != nil {
		return err
	}
	if err := exec("REVOKE CONNECT, TEMPORARY ON DATABASE " + ident(database) + " FROM PUBLIC"); err != nil {
		return err
	}
	if err := exec("GRANT CONNECT ON DATABASE " + ident(database) + " TO " + ident(user)); err != nil {
		return err
	}
	fmt.Fprintf(log, "the database %s, its user %s and the user's password are set\n", database, user)
	return nil
}

func ident(name string) string { return pgx.Identifier{name}.Sanitize() }

func literal(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

func derivedSalt(password string) []byte {
	mac := hmac.New(sha256.New, []byte(password))
	mac.Write([]byte("envoy single-node SCRAM salt"))
	return mac.Sum(nil)[:16]
}

func scramVerifier(password string, salt []byte) (string, error) {
	const iterations = 4096
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return "", err
	}
	keyed := func(name string) []byte {
		mac := hmac.New(sha256.New, salted)
		mac.Write([]byte(name))
		return mac.Sum(nil)
	}
	stored := sha256.Sum256(keyed("Client Key"))
	encode := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iterations, encode(salt), encode(stored[:]), encode(keyed("Server Key"))), nil
}
