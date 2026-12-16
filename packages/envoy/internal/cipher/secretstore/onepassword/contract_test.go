package onepassword_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/testexec"
)

// dropSectionVariable, set, makes TestTheStoreContractOverTheFake run the contract over a fake
// whose Get drops every item's cipher section (onepasswordtest.Fake.DropSection), which
// TestTheStoreContractCatchesADroppedCipherSection runs in a child.
const dropSectionVariable = "ONEPASSWORD_CONTRACT_DROP_SECTION"

// TestTheStoreContractOverTheFake runs the store contract on the store over the fake, on the rig
// the registry's run and the live run use (onepasswordtest.StoreRig), with a fake clock that Pass
// moves; with dropSectionVariable set, over a fake whose Get drops the cipher section.
func TestTheStoreContractOverTheFake(t *testing.T) {
	drop := os.Getenv(dropSectionVariable) != ""
	secretstoretest.StoreContract(t, "onepassword", func(*testing.T) secretstoretest.StoreRig {
		at := clocktest.New(time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC))
		fake := &onepasswordtest.Fake{Now: at.Now}
		if drop {
			fake.DropSection()
		}
		return onepasswordtest.StoreRig(fake, testVault, testPrefix, at.Now, func(_ *testing.T, d time.Duration) { at.Advance(d) })
	})
}

// TestTheStoreContractCatchesADroppedCipherSection is the store contract's own control, run on
// every push: over a fake whose Get answers each item without its cipher section, as a GetAll that
// dropped the section would, the store contract fails on the first tags it reads, so a store that
// lost its tags cannot pass it.
func TestTheStoreContractCatchesADroppedCipherSection(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run", "^TestTheStoreContractOverTheFake$", "-test.count=1", "-test.timeout=60s")
	cmd.Env = testexec.SelfEnv(os.Environ(), dropSectionVariable+"=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the store contract passed over a fake that drops the cipher section; want it to fail on the tags\n%s", out)
	}
	if want := "--- FAIL: TestTheStoreContractOverTheFake/onepassword/List_answers_each_secret_under_the_prefix_with_its_tags,_value_state_and_source"; !strings.Contains(string(out), want) {
		t.Fatalf("the output does not hold %q\n%s", want, out)
	}
}
