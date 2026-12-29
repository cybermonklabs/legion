package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestRegisterAsksAHelperWithNoCredentialOnce(t *testing.T) {
	t.Parallel()
	sock := filepath.Join(shortTempDir(t), "h.sock")
	reqs := fakeHelperAnswering(t, sock, func(call int) helper.Response {
		if call == 0 {
			return helper.Response{OK: true, State: "enrolling", Code: helper.CodeNoCredential}
		}
		return helper.Response{OK: true, State: "enrolled"}
	})
	wait := int((testwait.UntilGiveUp(t) + time.Hour) / time.Second)
	resp, err := registerWithPatience(sock, helper.Request{WaitSeconds: wait}, helperConnectPatience)
	if asked := len(reqs); err != nil || resp.Code != helper.CodeNoCredential || asked != 1 {
		t.Fatalf("register --wait %d on a helper whose first answer is that it holds no credential = %+v, %v after %d requests; want that first answer after one request", wait, resp, err, asked)
	}
}
