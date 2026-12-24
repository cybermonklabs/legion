//go:build !linux || (!amd64 && !arm64)

package launcher

import "errors"

func watchActorDrain(func(uint64)) (func(), error) {
	return nil, errors.New("actor drain handling needs Linux amd64 or arm64")
}
