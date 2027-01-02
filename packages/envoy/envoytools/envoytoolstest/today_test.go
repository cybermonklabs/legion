package envoytoolstest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

func TestTheFixedCopyReadsAsTodaysTypeScriptContract(t *testing.T) {
	root := testcheckout.RepositoryRoot(t)
	path := filepath.Join(root, filepath.FromSlash(toolContractPath))
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skipf("%s is gone, so the fixed copy is today's contract", toolContractPath)
	}
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != toolContract {
		t.Fatalf("%s differs from %s: copy the file again and update testdata/contract-constants.json", toolContractCopy, toolContractPath)
	}
	want := read(t, path, string(data), contractConstants(t, filepath.Join(root, "packages", "contracts", "src")))
	if got := Today(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("the fixed copy with testdata/contract-constants.json reads as\n%+v\nand the checkout's files as\n%+v", got, want)
	}
}
