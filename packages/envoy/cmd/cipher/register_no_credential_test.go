package main

import (
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/helper"
)

func TestRegisterAsksAHelperWithNoCredentialOnce(t *testing.T) {
	t.Parallel()
	sock := filepath.Join(shortTempDir(t), "h.sock")
	fakeHelperAnswering(t, sock, func(call int) helper.Response {
		if call == 0 {
			return helper.Response{OK: true, State: "enrolling", Code: helper.CodeNoCredential}
		}
		return helper.Response{OK: true, State: "enrolled"}
	})
	resp, err := registerWithPatience(sock, helper.Request{WaitSeconds: 10}, helperConnectPatience)
	if err != nil || resp.Code != helper.CodeNoCredential {
		t.Fatalf("register --wait 10 on a helper whose first answer is that it holds no credential = %+v, %v; want that first answer, not a second call's", resp, err)
	}
}
