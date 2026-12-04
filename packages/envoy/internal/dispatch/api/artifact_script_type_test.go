package api

import "testing"

// A file a person uploads under a JavaScript type is answered as text/plain; charset=utf-8, with
// its own bytes and its own Content-Disposition, at the version address and at the download
// address, on each of the four version routes, whether the upload declared the type
// (text/javascript) or its name gave it (x.mjs, with no declared type): under nosniff a browser
// runs no answer of another type as a script, so no upload passes the page policy's script-src
// 'self'. A PNG keeps its own type.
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
