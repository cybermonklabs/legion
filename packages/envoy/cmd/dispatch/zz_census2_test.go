package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func zzRunBinary(t *testing.T, binary, url string, args ...string) (int, string, string) {
	t.Helper()
	command := exec.Command(binary, args...)
	command.Env = append(slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, "DATABASE_URL=") }), "DATABASE_URL="+url)
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	err := command.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("%v: %v", args, err)
	}
	return command.ProcessState.ExitCode(), out.String(), errOut.String()
}

func TestZZCensusSecrets(t *testing.T) {
	rig := zzStart(t, issuelistseed.Sized(1200))
	next, before := os.Getenv(v1CompareHeadServerEnv), os.Getenv(v1CompareBaseServerEnv)
	good := rig.database.Pool.Config().ConnString()
	parsed, err := url.Parse(good)
	if err != nil {
		t.Fatal(err)
	}
	execV1(t, rig.database, "a role with a hard password", `do $$ begin create role zz_hard login password 'p@ss/w:rd#1'; exception when duplicate_object then alter role zz_hard password 'p@ss/w:rd#1'; end $$`)
	execV1(t, rig.database, "grant", `grant select on all tables in schema public to zz_hard`)
	encoded := *parsed
	encoded.User = url.UserPassword("zz_hard", "p@ss/w:rd#1")
	leaks := map[string]int{}
	for _, c := range []struct {
		name, dsn string
		want      int
	}{
		{"the database itself", good, 0},
		{"a password with its marks encoded", encoded.String(), 0},
		{"@ in the password", "postgres://u:zqhead@zqtail@127.0.0.1:1/x", 2},
		{"/ in the password", "postgres://u:zqhead/zqtail@127.0.0.1:1/x", 2},
		{"# in the password", "postgres://u:zqhead#zqtail@127.0.0.1:1/x", 2},
		{"? in the password", "postgres://u:zqhead?zqtail@127.0.0.1:1/x", 2},
		{"% in the password", "postgres://u:zqhead%zqtail@127.0.0.1:1/x", 2},
		{"a space in the password", "postgres://u:zqhead zqtail@127.0.0.1:1/x", 2},
		{"[ in the password", "postgres://u:zqhead[zqtail@127.0.0.1:1/x", 2},
		{"a port that is no number", "postgres://u:zqhead@127.0.0.1:zqtail/x", 2},
		{"an unknown sslmode", "postgres://u:zqhead@127.0.0.1:1/x?sslmode=requir", 2},
		{"password in the query", "postgres://u@127.0.0.1:1/x?password=zqhead&sslmode=requir", 2},
		{"a scheme with a capital", "Postgres://u:zqhead@127.0.0.1:1/x", 2},
		{"a scheme of one slash", "postgres:/u:zqhead@127.0.0.1:1/x", 2},
		{"no scheme", "u:zqhead@127.0.0.1:1/x", 2},
		{"quotes around it", `"postgres://u:zqhead@127.0.0.1:1/x"`, 2},
		{"a line feed at its end", "postgres://u:zqhead@127.0.0.1:1/x\n", 2},
		{"pairs, a space after password=", "host=127.0.0.1 port=1 user=u dbname=x password= zqhead sslmode=requir", 2},
		{"pairs, an open quote", "host=127.0.0.1 port=1 user=u dbname=x password='zqhead", 2},
		{"pairs, colons", "host:127.0.0.1 password:zqhead", 2},
		{"the password as the database", "postgres://127.0.0.1:1/u:zqhead@h/x", 2},
		{"a wrong password at the server", strings.Replace(encoded.String(), url.QueryEscape("p@ss/w:rd#1"), "zqhead", 1), -1},
		{"two hosts", "postgres://u:zqhead@127.0.0.1:1,127.0.0.1:2/x", 2},
	} {
		for _, args := range [][]string{{"census", "--issue-lists"}, {"census", "--store"}, {"delivery-audit"}, {"merge-window-tail"}} {
			if c.want == 0 && args[0] != "census" {
				continue
			}
			for side, binary := range map[string]string{"next": next, "21383ca6": before} {
				code, out, errOut := zzRunBinary(t, binary, c.dsn, args...)
				leaked := regexp.MustCompile(`zqhead|zqtail|w:rd`).FindString(out + errOut)
				if leaked != "" {
					leaks[side]++
				}
				if side == "next" {
					fmt.Printf("ZC secret, %s, %v: exit %d leaks %q: %.260q\n", c.name, args, code, leaked, errOut)
					if leaked != "" {
						t.Errorf("%s, %v prints %q", c.name, args, leaked)
					}
					if args[0] == "census" && args[1] == "--issue-lists" && c.want >= 0 && code != c.want {
						t.Errorf("%s: exit %d, want %d", c.name, code, c.want)
					}
				} else if leaked != "" {
					fmt.Printf("ZC secret, before, %s, %v: exit %d leaks %q\n", c.name, args, code, leaked)
				}
			}
		}
	}
	fmt.Printf("ZC secret, commands that print a part of a password: %v\n", leaks)
}

func TestZZCensusStoreSame(t *testing.T) {
	rig := zzStart(t, issuelistseed.Sized(3000))
	next, before := os.Getenv(v1CompareHeadServerEnv), os.Getenv(v1CompareBaseServerEnv)
	good := rig.database.Pool.Config().ConnString()
	moments := regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?Z?|\d+(\.\d+)?(ms|s)\b`)
	compare := func(name string) {
		for _, args := range [][]string{{"census", "--store"}, {"census", "--store", "--verbose"}, {"census", "--store", "--sizing"}} {
			c1, o1, e1 := zzRunBinary(t, next, good, args...)
			c2, o2, e2 := zzRunBinary(t, before, good, args...)
			a, b := moments.ReplaceAllString(o1, "T"), moments.ReplaceAllString(o2, "T")
			same := c1 == c2 && a == b && e1 == e2
			fmt.Printf("ZC store, %s, %v: exits %d and %d, %d lines, same %v %.200s\n", name, args, c1, c2, strings.Count(o1, "\n"), same, e1)
			if !same {
				la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
				for i := range min(len(la), len(lb)) {
					if la[i] != lb[i] {
						fmt.Printf("ZC store differs, line %d: %.200q | %.200q\n", i, la[i], lb[i])
						break
					}
				}
				t.Errorf("%s, %v: the two builds differ", name, args)
			}
		}
	}
	compare("as seeded")
	for _, s := range []string{`delete from graph_nodes where ctid in (select ctid from graph_nodes order by id limit 7)`, `delete from graph_tuples where ctid in (select ctid from graph_tuples limit 7)`} {
		tag, err := rig.database.Pool.Exec(context.Background(), s)
		fmt.Printf("ZC store fault: %.60s: %v %v\n", s, tag, err)
	}
	compare("with rows of the store deleted")
	execV1(t, rig.database, "a short timeout", `do $$ begin execute format('alter database %I set statement_timeout = ''5ms''', current_database()); end $$`)
	compare("in a database whose statement_timeout is 5 ms")
	code, out, errOut := zzRunBinary(t, next, good, "census", "--issue-lists")
	fmt.Printf("ZC issue lists where statement_timeout is 5 ms: exit %d %.80q %q\n", code, out, errOut)
	if code != 0 {
		t.Error("the issue lists census does not outlast the database's statement_timeout")
	}
}
