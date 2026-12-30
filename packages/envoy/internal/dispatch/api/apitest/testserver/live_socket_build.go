//go:build testhooks

package testserver

import (
	"net/url"

	"github.com/sjawhar/envoy/internal/contracts"
)

func LiveSocketOfBuild(rig *LiveSocketRig, build string) string {
	if build == "" {
		return rig.Url
	}
	return rig.Url + "?" + url.Values{contracts.LiveSocketWebBuildParam: {build}}.Encode()
}
