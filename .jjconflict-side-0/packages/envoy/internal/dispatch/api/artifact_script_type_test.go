package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"
)

// A file a person uploads under a JavaScript type is answered as text/plain; charset=utf-8, with
// its own bytes, at the version address and at the download address, whether the upload declared
// the type (text/javascript) or its name gave it (x.mjs, with no declared type): on each of the
// four version routes, with its own Content-Disposition, and on GET
// /api/v2/artifacts/{id}/versions/{number}. Under nosniff a browser runs no answer of another type
// as a script, so no answer of this server lets an upload pass the page policy's script-src 'self'.
// A PNG keeps its own type. A copy a browser stored under the JavaScript type from a build that
// sent one is out of the server's reach at the version address, whose answer the browser uses for
// a year without asking; at the download address the browser asks again and is answered the text.
// On /api/v2 the answer's type is in its ETag, so a reader who names the tag of the same bytes and
// name with no type in it, the tag such a build sent, is answered the text whole and not 304, which
// would leave it the script it holds; the PNG's tag is not that tag either, so its reader is sent
// the PNG once more.
func TestAnUploadedScriptIsAnsweredAsText(t *testing.T) {
	t.Parallel()
	handler, routes := downloadRoutes(t)
	script := []byte("export const reader = document.cookie;\n")
	module := []byte("import './widget.js';\n")
	image := pngBytes("pixels")
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			declared := uploadVersions(t, handler, route.owner, "widget.js", "text/javascript", script)
			named := uploadVersions(t, handler, route.owner, "x.mjs", "", module)
			shot := uploadVersions(t, handler, route.owner, "shot.png", "image/png", image)
			for _, read := range []fileVersionRead{
				{route.version(declared, 1), "text/plain; charset=utf-8", script, `attachment; filename="widget.js"; filename*=UTF-8''widget.js`},
				{route.version(named, 1), "text/plain; charset=utf-8", module, `attachment; filename="x.mjs"; filename*=UTF-8''x.mjs`},
				{route.version(shot, 1), "image/png", image, `attachment; filename="shot.png"; filename*=UTF-8''shot.png`},
			} {
				requireFileVersion(t, handler, read, versionAddressCache)
				read.address += "?download=true"
				requireFileVersion(t, handler, read, downloadAddressCache)
			}
		})
	}
	t.Run("by id on /api/v2", func(t *testing.T) {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "FILES", "title": "Read on /api/v2", "spec": "# Read on /api/v2",
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the issue read on /api/v2: status=%d body=%s", created.Code, created.Body.String())
		}
		owner := "/api/v1/issues/" + decodeBody[struct {
			Key string `json:"key"`
		}](t, created).Key
		for _, row := range []struct {
			name, declared, answered string
			content                  []byte
		}{
			{"widget.js", "text/javascript", "text/plain; charset=utf-8", script},
			{"x.mjs", "", "text/plain; charset=utf-8", module},
			{"shot.png", "image/png", "image/png", image},
		} {
			artifact := uploadVersions(t, handler, owner, row.name, row.declared, row.content)
			// The tag of these bytes under this name with no type in it: the quoted lower-case hex
			// SHA-256 of the stored SHA-256 in hex, a newline and the file name.
			stored := sha256.Sum256(row.content)
			typeless := sha256.Sum256([]byte(hex.EncodeToString(stored[:]) + "\n" + row.name))
			typelessTag := `"` + hex.EncodeToString(typeless[:]) + `"`
			version := "/api/v2/artifacts/" + artifact.ID + "/versions/1"
			for _, address := range []string{version, version + "?download=true"} {
				what := "GET " + address + " (" + row.name + ")"
				first := listRead(t, handler, address, listReadOptions{})
				tag := first.Header().Get("ETag")
				if first.Code != http.StatusOK || !bytes.Equal(first.Body.Bytes(), row.content) || !strongETag(tag) {
					t.Errorf("%s answered %d with %q and ETag %q, want 200 with the version's bytes and a quoted tag", what, first.Code, first.Body.Bytes(), tag)
					continue
				}
				if got := first.Header().Get("Content-Type"); got != row.answered {
					t.Errorf("%s answered Content-Type %q, want %q", what, got, row.answered)
				}

				again := listRead(t, handler, address, listReadOptions{etag: tag})
				requireNotModified(t, again, tag, what+" naming its own tag")
				if got := again.Header().Values("Content-Type"); len(got) > 0 {
					t.Errorf("%s naming its own tag: its 304 carries Content-Type %q, want none", what, got)
				}

				if tag == typelessTag {
					t.Errorf("%s carries ETag %s, the tag of its bytes and name with no type in it", what, tag)
				}
				held := listRead(t, handler, address, listReadOptions{etag: typelessTag})
				if held.Code != http.StatusOK || !bytes.Equal(held.Body.Bytes(), row.content) {
					t.Errorf("%s naming the tag with no type in it, %s, answered %d with %q, want 200 with the version's bytes",
						what, typelessTag, held.Code, held.Body.Bytes())
				} else if got := held.Header().Get("Content-Type"); got != row.answered {
					t.Errorf("%s naming the tag with no type in it answered Content-Type %q, want %q", what, got, row.answered)
				}
			}
		}
	})
}

// A stored type is answered as text/plain; charset=utf-8 where a browser could read a JavaScript
// type in it: any of the standard's JavaScript essences, in any case, with or without parameters,
// and as any part of a comma-separated list, the last valid part of which a browser takes. Every
// other type is answered as stored, and none as application/octet-stream.
func TestAFileVersionIsAnsweredUnderNoScriptType(t *testing.T) {
	t.Parallel()
	for stored, want := range map[string]string{
		"text/javascript":                  "text/plain; charset=utf-8",
		"text/javascript; charset=utf-8":   "text/plain; charset=utf-8",
		"Application/X-JavaScript":         "text/plain; charset=utf-8",
		" text/ecmascript ;version=5":      "text/plain; charset=utf-8",
		"text/javascript1.5":               "text/plain; charset=utf-8",
		"text/plain, text/javascript":      "text/plain; charset=utf-8",
		"text/plain":                       "text/plain",
		"application/json; charset=utf-8":  "application/json; charset=utf-8",
		"image/png":                        "image/png",
		"application/javascript-not-quite": "application/javascript-not-quite",
		"":                                 "application/octet-stream",
	} {
		if got := versionAnswerType(stored); got != want {
			t.Errorf("versionAnswerType(%q) = %q, want %q", stored, got, want)
		}
	}
}
