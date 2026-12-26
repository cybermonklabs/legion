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
	"github.com/sjawhar/envoy/rolegeneration"
)

const (
	superuserName     = "postgres"
	brokerUser        = "broker"
	brokerDatabase    = "broker"
	provisionUser     = "role_generation"
	roleServiceUser   = "role_service"
	authorityDatabase = "role_generation"
	addressSetting    = "--address"
)

type names struct {
	broker, provision, roleService, writer, brokerDatabase, authorityDatabase string
}

var setupNames = names{
	broker: brokerUser, provision: provisionUser, roleService: roleServiceUser, writer: rolegeneration.WriterRole,
	brokerDatabase: brokerDatabase, authorityDatabase: authorityDatabase,
}

func databaseCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("envoy-infra single-node database", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	address := fs.String("address", "", "")
	broker := fs.String("broker-database", "", "")
	provision := fs.String("provision-database", "", "")
	roleService := fs.String("role-service-database", "", "")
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
	if fs.NArg() > 0 || *address == "" || *broker == "" || *provision == "" || *roleService == "" || *wait < 0 {
		return usage("--address, --broker-database, --provision-database and --role-service-database are required, and --wait is 0 or more")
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
	passwords := map[string]string{}
	for _, u := range databaseUsers(*broker, *provision, *roleService) {
		password, err := readPassword(filepath.Join(u.dir, "pgpass"), u.database, u.user)
		if err != nil {
			return fail(err)
		}
		passwords[u.user] = password
	}
	ctx, cancel := context.WithTimeout(context.Background(), *wait+time.Minute)
	defer cancel()
	conn, err := connect(ctx, *address, *wait, stdout)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if err := apply(ctx, conn, setupNames, passwords, stdout); err != nil {
		return fail(err)
	}
	return 0
}

func readPassword(path, database, user string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	match := pgpassShape.FindSubmatch(raw)
	if match == nil || string(match[1]) != database || string(match[2]) != user {
		return "", fmt.Errorf("%s is not *:*:%s:%s:<64 hex digits>", path, database, user)
	}
	return string(match[3]), nil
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

func apply(ctx context.Context, conn *pgx.Conn, n names, passwords map[string]string, log io.Writer) error {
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
	role := func(name, attributes string) error {
		found, err := exists("SELECT FROM pg_roles WHERE rolname = $1", name)
		if err != nil {
			return err
		}
		if !found {
			if err := exec("CREATE ROLE " + ident(name)); err != nil {
				return err
			}
			fmt.Fprintf(log, "made the role %s\n", name)
		}
		return exec("ALTER ROLE " + ident(name) + " " + attributes)
	}
	for _, user := range []struct{ role, password string }{
		{n.broker, passwords[brokerUser]}, {n.provision, passwords[provisionUser]}, {n.roleService, passwords[roleServiceUser]},
	} {
		verifier, err := scramVerifier(user.password, derivedSalt(user.password))
		if err != nil {
			return err
		}
		if err := role(user.role, "LOGIN PASSWORD "+literal(verifier)); err != nil {
			return err
		}
	}
	if err := role(n.writer, "NOLOGIN"); err != nil {
		return err
	}
	if err := exec("GRANT " + ident(n.writer) + " TO " + ident(n.roleService)); err != nil {
		return err
	}
	for _, database := range []struct {
		name, owner string
		users       []string
	}{
		{n.brokerDatabase, n.broker, []string{n.broker}},
		{n.authorityDatabase, n.provision, []string{n.provision, n.roleService}},
	} {
		found, err := exists("SELECT FROM pg_database WHERE datname = $1", database.name)
		if err != nil {
			return err
		}
		if !found {
			if err := exec("CREATE DATABASE " + ident(database.name) + " OWNER " + ident(database.owner)); err != nil {
				return err
			}
			fmt.Fprintf(log, "made the database %s\n", database.name)
		} else if err := exec("ALTER DATABASE " + ident(database.name) + " OWNER TO " + ident(database.owner)); err != nil {
			return err
		}
		if err := exec("REVOKE CONNECT, TEMPORARY ON DATABASE " + ident(database.name) + " FROM PUBLIC"); err != nil {
			return err
		}
		grantees := make([]string, len(database.users))
		for i, user := range database.users {
			grantees[i] = ident(user)
		}
		if err := exec("GRANT CONNECT ON DATABASE " + ident(database.name) + " TO " + strings.Join(grantees, ", ")); err != nil {
			return err
		}
	}
	if err := exec("ALTER DATABASE " + ident(n.authorityDatabase) + " SET synchronous_commit = on"); err != nil {
		return err
	}
	fmt.Fprintf(log, "the databases %s and %s, their users and each password are set\n", n.brokerDatabase, n.authorityDatabase)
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
