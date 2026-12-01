// packages/envoy/internal/cipher/proxy/way/grant_minter_test.go
//
// The row that mints a minted grant's token, in package way: Table.GrantMinter asks the code an
// unexported mints() beside GrantMinter, so only this package's code can be one, and a stub that
// answers it must be declared here.
package way

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// minterStub is a row's code that mints a grant's token when it was given what minting needs.
type minterStub struct {
	given bool
}

func (minterStub) Claims(c *Call) (string, bool)                 { return c.Slot, false }
func (minterStub) Admit(*Call) *Refusal                          { return nil }
func (minterStub) Inject(context.Context, *Call) (Out, *Refusal) { return Out{}, nil }
func (minterStub) MintGrantToken(context.Context, oauthstore.MintedGrant) (string, error) {
	return "minted", nil
}
func (m minterStub) mints() bool { return m.given }

// plainStub is a row's code that mints nothing.
type plainStub struct{}

func (plainStub) Claims(c *Call) (string, bool)                 { return c.Slot, false }
func (plainStub) Admit(*Call) *Refusal                          { return nil }
func (plainStub) Inject(context.Context, *Call) (Out, *Refusal) { return Out{}, nil }

// TestGrantMinterIsTheRowThatMints: the table's minter is the row whose code mints, while it was
// given what minting needs; a table whose minting row was given none, and one with no minting
// row, has no minter.
func TestGrantMinterIsTheRowThatMints(t *testing.T) {
	minter := minterStub{given: true}
	got, ok := Table{{Name: "plain", Code: plainStub{}}, {Name: "mints", Code: minter}}.GrantMinter()
	if !ok || got != minter {
		t.Errorf("GrantMinter() = %v, %v; want the code of the row that mints", got, ok)
	}
	if got, ok := (Table{{Name: "mints", Code: minterStub{given: false}}}).GrantMinter(); ok {
		t.Errorf("GrantMinter() of a minting row given no tokens = %v, true; want none", got)
	}
	if got, ok := (Table{{Name: "plain", Code: plainStub{}}}).GrantMinter(); ok {
		t.Errorf("GrantMinter() of a table with no minting row = %v, true; want none", got)
	}
}
