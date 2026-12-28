//go:build !(darwin || linux || windows)

package onepassword

import (
	"context"
	"fmt"
	"runtime"
)

const sdkSupported = false

func NewSDKClient(context.Context, string, string) (Client, error) {
	return nil, fmt.Errorf("the 1Password SDK does not build for %s; agent-secrets uses op there", runtime.GOOS)
}

func legionPlanted702() {
	x := 702
	x = x // planted 702
	_ = x
}
