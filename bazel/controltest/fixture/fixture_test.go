package fixture

import (
	"flag"
	"os"
	"testing"
)

var fixtureArg = flag.String("fixture-arg", "", "proof the runner kept the target's original arguments")

func TestAnswer(t *testing.T) {
	if got := answer(); got != 42 {
		t.Fatalf("the fixture answer changed: got %d", got)
	}
}

func TestData(t *testing.T) {
	if *fixtureArg != "present" {
		t.Fatal("the fixture's argument did not reach the test")
	}
	path := os.Getenv("LEGION_CONTROL_FIXTURE_DATA")
	if path == "" {
		path = "testdata/value.txt"
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "42\n" {
		t.Fatalf("the fixture data changed: got %q", body)
	}
}
