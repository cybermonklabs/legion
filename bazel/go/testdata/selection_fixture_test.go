package selectionfixture

import (
	"flag"
	"fmt"
	"os"
	"testing"
)

func init() {
	flag.Bool("gate", false, "toggle `mode`")
}

func TestMain(m *testing.M) {
	flag.String("late", "", "a value registered in TestMain")
	flag.Parse()
	if os.Getenv("SELECTION_FIXTURE_LIST_NOISE") != "" && flag.Lookup("test.list").Value.String() != "" {
		fmt.Println("TestMine")
	}
	os.Exit(m.Run())
}

func TestMine(t *testing.T) {
	t.Run("left", func(t *testing.T) {})
	t.Run("right", func(t *testing.T) {})
}

func TestOrdinary(*testing.T) {}
func TestOther(*testing.T)    {}

func BenchmarkListing(*testing.B) {}
