package apitest

import "strings"

// UploadsAt is the address under api, /api/v1 or /api/v2, that stores an artifact of owner:
// issues/<key>, projects/<key> or agents/<session>.
func UploadsAt(api, owner string) string {
	kind, key, _ := strings.Cut(owner, "/")
	if api == "/api/v1" {
		return api + "/" + owner + "/artifacts"
	}
	return api + "/artifacts?" + strings.TrimSuffix(kind, "s") + "=" + key
}
