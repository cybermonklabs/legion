//go:build basebuild

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/pmezard/go-difflib/difflib"
)

func v1SameCatalogEquivalent(base, head []byte) bool {
	return v1SameCatalogDifference(base, head) == ""
}

func v1SameCatalogHoldsD(raw []byte) bool {
	catalog, ok := v1SameCatalogObject(raw)
	if !ok {
		return false
	}
	var routes []json.RawMessage
	if json.Unmarshal(catalog["routes"], &routes) != nil {
		return false
	}
	var held [len(v1SameCatalogD)]int
	for _, route := range routes {
		fields, ok := v1SameCatalogObject(route)
		if !ok {
			return false
		}
		var method, path string
		if json.Unmarshal(fields["method"], &method) != nil || json.Unmarshal(fields["path"], &path) != nil {
			return false
		}
		for index, delta := range v1SameCatalogD {
			if method != "GET" || path != delta.path {
				continue
			}
			prefix, _ := json.Marshal(delta.head)
			description := fields["description"]
			if !bytes.HasPrefix(description, prefix[:len(prefix)-1]) || bytes.Count(description, prefix[1:len(prefix)-1]) != 1 {
				return false
			}
			held[index]++
		}
	}
	for _, times := range held {
		if times != 1 {
			return false
		}
	}
	return true
}

func v1SameCatalogDifference(base, head []byte) string {
	if v1SameCatalogHoldsD(base) {
		if !bytes.Equal(base, head) {
			return "the catalog differs from a base that already holds D: " + v1SameDifference(200, head, 200, base)
		}
		return ""
	}
	catalog, ok := v1SameCatalogObject(base)
	if !ok {
		return "the base catalog is not a JSON object with unique fields"
	}
	var routes []json.RawMessage
	if json.Unmarshal(catalog["routes"], &routes) != nil {
		return "the base catalog has no routes array"
	}
	type replacement struct {
		start, end int
		prefix     []byte
	}
	var replacements [len(v1SameCatalogD)]replacement
	var seen [len(v1SameCatalogD)]bool
	count, growth := 0, 0
	for row, route := range routes {
		fields, ok := v1SameCatalogObject(route)
		if !ok {
			return fmt.Sprintf("base catalog route %d is not a JSON object with unique fields", row)
		}
		var method, path string
		if json.Unmarshal(fields["method"], &method) != nil || json.Unmarshal(fields["path"], &path) != nil {
			return fmt.Sprintf("base catalog route %d has no method/path key", row)
		}
		for index, delta := range v1SameCatalogD {
			if method != "GET" || path != delta.path {
				continue
			}
			if seen[index] {
				return fmt.Sprintf("the base catalog duplicates GET %s", path)
			}
			seen[index] = true
			oldPrefix, _ := json.Marshal(delta.base)
			newPrefix, _ := json.Marshal(delta.head)
			description := fields["description"]
			if !bytes.HasPrefix(description, oldPrefix[:len(oldPrefix)-1]) ||
				bytes.Count(description, oldPrefix[1:len(oldPrefix)-1]) != 1 ||
				bytes.Contains(description, newPrefix[1:len(newPrefix)-1]) {
				return fmt.Sprintf("base catalog GET %s does not contain exactly one approved old description prefix", path)
			}
			if bytes.Count(base, route) != 1 || bytes.Count(route, description) != 1 {
				return fmt.Sprintf("base catalog GET %s has an ambiguous raw route or description", path)
			}
			start := bytes.Index(base, route) + bytes.Index(route, description)
			if count > 0 && start < replacements[count-1].end {
				return fmt.Sprintf("base catalog GET %s overlaps another approved description", path)
			}
			replacements[count] = replacement{
				start: start, end: start + len(oldPrefix) - 1, prefix: newPrefix[:len(newPrefix)-1],
			}
			growth += len(newPrefix) - len(oldPrefix)
			count++
		}
	}
	if count != len(v1SameCatalogD) {
		for index, found := range seen {
			if !found {
				return fmt.Sprintf("the base catalog has no GET %s", v1SameCatalogD[index].path)
			}
		}
	}
	transformed := make([]byte, 0, len(base)+growth)
	offset := 0
	for _, replacement := range replacements {
		transformed = append(transformed, base[offset:replacement.start]...)
		transformed = append(transformed, replacement.prefix...)
		offset = replacement.end
	}
	transformed = append(transformed, base[offset:]...)
	if !bytes.Equal(transformed, head) {
		return "the catalog differs after exactly D: " + v1SameDifference(200, head, 200, transformed)
	}
	return ""
}

func v1SameCatalogObject(raw []byte) (map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, false
		}
		key, ok := token.(string)
		if _, duplicate := fields[key]; !ok || duplicate {
			return nil, false
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, false
		}
		fields[key] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, false
	}
	return fields, true
}

func v1SameCatalogRawDiff(base, head []byte, name string) (string, error) {
	return difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: difflib.SplitLines(string(base)), B: difflib.SplitLines(string(head)),
		FromFile: name + ".base.body", ToFile: name + ".head.body", Context: 3,
	})
}

var v1SameCatalogD = [...]struct {
	path, base, head string
}{
	{
		path: "/api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
		base: "Download one version of an agent's conversation's file or image, as the issue form serves it: its bytes under its own content type, or text/plain; charset=utf-8 where that type is a JavaScript type, so no upload runs as a script (a browser may still reuse unasked, for up to a year, a copy it stored under a JavaScript type from an earlier release, but not a ?download=true copy, which it asks for again), with Content-Disposition: attachment naming the file's name, -v<number> before the extension for an older version (report-v2.pdf), and Cache-Control: private, max-age=31536000, immutable. With ?download=true the answer carries Content-Disposition: attachment with that name and Cache-Control: private, no-cache. A conversation holds no document, so no version here answers Markdown. {number} is a version from 1 to 2147483647 (the largest the store holds), and any other is 400 INVALID_VERSION.",
		head: "Download one version of an agent's conversation's file or image, as the issue form serves it: its bytes under its own content type, or text/plain; charset=utf-8 where that type is a JavaScript type, so no upload runs as a script (a browser may still reuse unasked, for up to a year, a copy it stored under a JavaScript type from an earlier release, but not a ?download=true copy, which it asks for again), with Content-Disposition: attachment naming the file's name and -v<number> before the extension for an older version (report-v2.pdf). Successful answers carry Cache-Control: private, no-cache so each use revalidates the request's caller. Answers vary on Authorization, Cookie, X-Dispatch-User and X-Goog-IAP-JWT-Assertion, beside their other Vary fields. Caller-bearing errors carry private, no-store unless they already prohibit storage. With ?download=true the answer carries Content-Disposition: attachment with that name. A conversation holds no document, so no version here answers Markdown. {number} is a version from 1 to 2147483647 (the largest the store holds), and any other is 400 INVALID_VERSION.",
	},
	{
		path: "/api/v1/artifacts/{id}/versions/{number}",
		base: "One version of a document, a file or an image. A named or settled document version answers as JSON; a file or an image version answers its bytes under its own content type, with Content-Disposition: attachment naming the artifact's name, -v<number> before the extension for an older version (report-v2.pdf), and Cache-Control: private, max-age=31536000, immutable. With ?download=true every kind answers Content-Disposition: attachment with that name and Cache-Control: private, no-cache, and a document answers its Markdown as text/markdown, its name ending in .md when the stored name has no Markdown extension. {number} is a version from 1 to 2147483647 (the largest the store holds), and any other is 400 INVALID_VERSION. A version's author carries proven: true only when the credential of every write that author made to the version proved it. With ?blocks=true a document version's JSON carries that version's typed blocks, each under the id its opening line writes, with byte ranges into the markdown of the same answer: the version as this build renders it." +
			"\n\n" +
			"For a version stored in the bucket, a failed bucket read gives 502 FILE_STORE_UNAVAILABLE. With no " +
			"configured bucket the v1 route gives 503 FILE_STORE_UNAVAILABLE.\n\n" +
			"File and image versions use Content-Disposition: attachment with the artifact's stored name. For an " +
			"older version, Dispatch adds -v<number> before the last extension, as in report-v2.pdf. If the name " +
			"has no period after its first character, Dispatch adds the suffix at the end, as in Makefile-v1 or " +
			".env-v1.\n\n" +
			"The response keeps the stored bytes and stored type unchanged, but versionAnswerType answers any " +
			"JavaScript MIME type as text/plain; charset=utf-8. This includes every JavaScript type in the MIME " +
			"Sniffing standard, even one part of a comma-separated list. With nosniff, a browser cannot run the " +
			"upload as a script under the page policy's script-src 'self'.\n\n" +
			"For file or image bytes without ?download=true, Dispatch sends Cache-Control: private, max-age=31536000, immutable" +
			" and the bytes' SHA-256 as ETag. The bytes of a version do not change and " +
			"the route requires authentication. Document JSON and error responses carry no version cache header." +
			" A browser can still reuse a version response stored under a JavaScript type by an earlier build " +
			"for the immutable cache lifetime above without contacting Dispatch. A ?download=true response " +
			"requires revalidation before every use and receives text/plain; charset=utf-8 instead." +
			"\n\n" +
			"The web app's Download links use ?download=true. Only the exact value true selects a download. Every " +
			"kind then uses Content-Disposition: attachment and Cache-Control: private, no-cache. A browser " +
			"revalidates its copy so it can use the current name and version suffix. A document download is " +
			"Markdown with Content-Type: text/markdown; charset=utf-8, not JSON. The download name gets .md if it " +
			"has neither .md nor .markdown, ignoring case. A download gives the stored Markdown, as does a JSON " +
			"read without ?blocks=true.\n\n" +
			"Use exactly ?blocks=true on a document JSON read to include its typed blocks. Each block gives the " +
			"opening line's id, type, attributes, token and from and to byte offsets in the returned markdown. " +
			"The response member blocks holds the list. " +
			"Dispatch renders the version with this build, then returns its matching sha256 and size. An element " +
			"this build cannot read gives 409 DOC_NEWER_CONTENT. Untyped blocks are not listed. Version blocks " +
			"have zero references and no embedding because those values belong to the live document. Add " +
			"task-identities=true to include block_id on plan_task blocks only: the graph address " +
			"(artifact ref_key, #, and the block's id), followed by @ and the first version in which that " +
			"block was present as a plan_task without interruption up to the requested version.",
		head: "One version of a document, a file or an image. A named or settled document version answers as JSON; a file or an image version answers its bytes under its own content type, with Content-Disposition: attachment naming the artifact's name and -v<number> before the extension for an older version (report-v2.pdf). Successful answers carry Cache-Control: private, no-cache so each use revalidates the request's caller. With ?download=true every kind answers Content-Disposition: attachment with that name, and a document answers its Markdown as text/markdown, its name ending in .md when the stored name has no Markdown extension. {number} is a version from 1 to 2147483647 (the largest the store holds), and any other is 400 INVALID_VERSION. A version's author carries proven: true only when the credential of every write that author made to the version proved it. With ?blocks=true a document version's JSON carries that version's typed blocks, each under the id its opening line writes, with byte ranges into the markdown of the same answer: the version as this build renders it." +
			"\n\n" +
			"For a version stored in the bucket, a failed bucket read gives 502 FILE_STORE_UNAVAILABLE. With no " +
			"configured bucket the v1 route gives 503 FILE_STORE_UNAVAILABLE.\n\n" +
			"File and image versions use Content-Disposition: attachment with the artifact's stored name. For an " +
			"older version, Dispatch adds -v<number> before the last extension, as in report-v2.pdf. If the name " +
			"has no period after its first character, Dispatch adds the suffix at the end, as in Makefile-v1 or " +
			".env-v1.\n\n" +
			"The response keeps the stored bytes and stored type unchanged, but versionAnswerType answers any " +
			"JavaScript MIME type as text/plain; charset=utf-8. This includes every JavaScript type in the MIME " +
			"Sniffing standard, even one part of a comma-separated list. With nosniff, a browser cannot run the " +
			"upload as a script under the page policy's script-src 'self'.\n\n" +
			"For file or image bytes without ?download=true, Dispatch sends the bytes' SHA-256 as ETag. " +
			"The bytes of a version do not change, but its caller metadata is private and requires revalidation. " +
			"Answers vary on Authorization, Cookie, X-Dispatch-User and X-Goog-IAP-JWT-Assertion, beside their other " +
			"Vary fields. Caller-bearing errors carry private, no-store unless they already prohibit storage. " +
			"A browser can still reuse a version response stored under a JavaScript type by an earlier build " +
			"for that response's immutable cache lifetime without contacting Dispatch. A ?download=true response " +
			"requires revalidation before every use and receives text/plain; charset=utf-8 instead." +
			"\n\n" +
			"The web app's Download links use ?download=true. Only the exact value true selects a download. Every " +
			"kind then uses Content-Disposition: attachment and Cache-Control: private, no-cache. A browser " +
			"revalidates its copy so it can use the current name and version suffix. A document download is " +
			"Markdown with Content-Type: text/markdown; charset=utf-8, not JSON. The download name gets .md if it " +
			"has neither .md nor .markdown, ignoring case. A download gives the stored Markdown, as does a JSON " +
			"read without ?blocks=true.\n\n" +
			"Use exactly ?blocks=true on a document JSON read to include its typed blocks. Each block gives the " +
			"opening line's id, type, attributes, token and from and to byte offsets in the returned markdown. " +
			"The response member blocks holds the list. " +
			"Dispatch renders the version with this build, then returns its matching sha256 and size. An element " +
			"this build cannot read gives 409 DOC_NEWER_CONTENT. Untyped blocks are not listed. Version blocks " +
			"have zero references and no embedding because those values belong to the live document. Add " +
			"task-identities=true to include block_id on plan_task blocks only: the graph address " +
			"(artifact ref_key, #, and the block's id), followed by @ and the first version in which that " +
			"block was present as a plan_task without interruption up to the requested version.",
	},
	{
		path: "/api/v1/references/questions",
		base: "The question map of one reference source's document: ?kind= one of artifact, ask, comment or message and ?id= that source's whole uuid or a unique prefix of 8 characters or more. Answers {document, questions}: document the uuid of the document the source's text belongs to - its own for a document version, the document an ask or a comment is written on or anchored to, its issue's spec for an issue message - and questions each `:::ask{#id}` block that document's latest version declares, by block id, with the whole id of the ask settlement made for it and that ask's `dispatch://` address, which is what a `#id` in the source's text names and the address its edge is stored under (empty for an ask on an agent conversation's document, which no address names). A block no ask is settled for yet is absent, and a document declaring none answers []. " +
			"A 200 read by a whole id carries a sealed ETag, `\"qm3.<base64url>\"`: an AES-256-GCM seal, under a key derived from DISPATCH_SIGNING_KEY, of the revision of each key the map is made of, which the database's triggers move at every write of it (migration 20261203165018_question_map_revisions and the nine trigger migrations after it, 20261203165019 to 20261203165027). " +
			"No ETag goes on a map that holds a copy whose source only its opening line names, on a read that meets a row in a shape no route writes (a copy whose source ask is on no document or missing, or a scope walk reading a comment or ask of another owner), on a read of kind=artifact by a whole id of a document that is not stored or that the reader may not see, which answers [] as a document declaring none does, on a read by an id prefix, or on a refusal. " +
			"Sending If-None-Match answers 304 Not Modified with the tag and no body, from one statement over the revision tables, only when it holds the tag of the caller's last answer, alone or in a comma-separated list of at most 8" +
			" entity tags compared weakly (RFC 9110 §13.1.2, with `*` read as no field), while no write of the map's document, of a document its copies are read from, of the owner's reply chains, primary spec, copies, removals or node visibility, or of the project's access has been made. A longer list reads the map, which answers 200 with a fresh tag. " +
			"A tag opens only for the reader, the source, the build and the Dispatch-Trees variant it was sealed for. Two reads of one state give two tags. " +
			"The map of an ask, a comment or a message carries Cache-Control: private, max-age=60 and Vary: Cookie on both 200 and 304, so a browser answers a repeat within the minute from its own cache, and only under the sign-in that read it; the map of a document (kind=artifact), which an event refreshes, and every refusal carry no cache header. " +
			"GET /api/v2/asks?source=<kind>:<id>, its /api/v2 successor, reads the same map and answers no ETag and no 304. " +
			"A source whose text belongs to no document - a direct message, an id nothing holds (an ask, comment or message id, or a kind=artifact id prefix; a whole kind=artifact id nothing holds answers [], as above) - and an ask, comment or message source whose document the reader may not see are 404 NOT_FOUND; a kind that is none of the four is 400 INVALID_KIND; a missing id is 400 INVALID_QUERY; an id prefix two sources carry is 409 ID_AMBIGUOUS.",
		head: "The question map of one reference source's document: ?kind= one of artifact, ask, comment or message and ?id= that source's whole uuid or a unique prefix of 8 characters or more. Answers {document, questions}: document the uuid of the document the source's text belongs to - its own for a document version, the document an ask or a comment is written on or anchored to, its issue's spec for an issue message - and questions each `:::ask{#id}` block that document's latest version declares, by block id, with the whole id of the ask settlement made for it and that ask's `dispatch://` address, which is what a `#id` in the source's text names and the address its edge is stored under (empty for an ask on an agent conversation's document, which no address names). A block no ask is settled for yet is absent, and a document declaring none answers []. " +
			"A 200 read by a whole id carries a sealed ETag, `\"qm3.<base64url>\"`: an AES-256-GCM seal, under a key derived from DISPATCH_SIGNING_KEY, of the revision of each key the map is made of, which the database's triggers move at every write of it (migration 20261203165018_question_map_revisions and the nine trigger migrations after it, 20261203165019 to 20261203165027). " +
			"No ETag goes on a map that holds a copy whose source only its opening line names, on a read that meets a row in a shape no route writes (a copy whose source ask is on no document or missing, or a scope walk reading a comment or ask of another owner), on a read of kind=artifact by a whole id of a document that is not stored or that the reader may not see, which answers [] as a document declaring none does, on a read by an id prefix, or on a refusal. " +
			"Sending If-None-Match answers 304 Not Modified with the tag and no body, from one statement over the revision tables, only when it holds the tag of the caller's last answer, alone or in a comma-separated list of at most 8" +
			" entity tags compared weakly (RFC 9110 §13.1.2, with `*` read as no field), while no write of the map's document, of a document its copies are read from, of the owner's reply chains, primary spec, copies, removals or node visibility, or of the project's access has been made. A longer list reads the map, which answers 200 with a fresh tag. " +
			"A tag opens only for the reader, the source, the build and the Dispatch-Trees variant it was sealed for. Two reads of one state give two tags. " +
			"All maps, including kind=artifact, carry Cache-Control: private, no-cache on 200 and 304 so each use revalidates the request's caller. All answers vary on Authorization, Cookie, X-Dispatch-User and X-Goog-IAP-JWT-Assertion, beside their other Vary fields. Caller-bearing refusals carry private, no-store unless they already prohibit storage. " +
			"GET /api/v2/asks?source=<kind>:<id>, its /api/v2 successor, reads the same map and answers no ETag and no 304. " +
			"A source whose text belongs to no document - a direct message, an id nothing holds (an ask, comment or message id, or a kind=artifact id prefix; a whole kind=artifact id nothing holds answers [], as above) - and an ask, comment or message source whose document the reader may not see are 404 NOT_FOUND; a kind that is none of the four is 400 INVALID_KIND; a missing id is 400 INVALID_QUERY; an id prefix two sources carry is 409 ID_AMBIGUOUS.",
	},
}

type v1SameCatalogFixtureRoute struct {
	Method      string   `json:"method"`
	Path        string   `json:"path"`
	Auth        string   `json:"auth"`
	Scopes      []string `json:"scopes,omitempty"`
	Description string   `json:"description"`
}

func v1SameCatalogFixture(head bool) []v1SameCatalogFixtureRoute {
	noHistory := " This route keeps no history and answers the present only. It refuses as_of with 400 AS_OF_NOT_SERVED, and a read-only token that carries a cut with 403 AS_OF_TOKEN_NOT_SERVED."
	routes := []v1SameCatalogFixtureRoute{
		{
			Method: "GET", Path: "/api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}", Auth: "any",
			Description: "Download one version of an agent's conversation's file or image, as the issue form serves it: its bytes under its own content type, or text/plain; charset=utf-8 where that type is a JavaScript type, so no upload runs as a script (a browser may still reuse unasked, for up to a year, a copy it stored under a JavaScript type from an earlier release, but not a ?download=true copy, which it asks for again), with Content-Disposition: attachment naming the file's name, -v<number> before the extension for an older version (report-v2.pdf), and Cache-Control: private, max-age=31536000, immutable. With ?download=true the answer carries Content-Disposition: attachment with that name and Cache-Control: private, no-cache. A conversation holds no document, so no version here answers Markdown. {number} is a version from 1 to 2147483647 (the largest the store holds), and any other is 400 INVALID_VERSION." + noHistory,
		},
		{
			Method: "GET", Path: "/api/v1/artifacts/{id}/versions/{number}", Auth: "any",
			Description: "One version of a document, a file or an image. A named or settled document version answers as JSON; a file or an image version answers its bytes under its own content type, with Content-Disposition: attachment naming the artifact's name, -v<number> before the extension for an older version (report-v2.pdf), and Cache-Control: private, max-age=31536000, immutable. With ?download=true every kind answers Content-Disposition: attachment with that name and Cache-Control: private, no-cache, and a document answers its Markdown as text/markdown, its name ending in .md when the stored name has no Markdown extension. {number} is a version from 1 to 2147483647 (the largest the store holds), and any other is 400 INVALID_VERSION. A version's author carries proven: true only when the credential of every write that author made to the version proved it. With ?blocks=true a document version's JSON carries that version's typed blocks, each under the id its opening line writes, with byte ranges into the markdown of the same answer: the version as this build renders it.\n\n" +
				"For a version stored in the bucket, a failed bucket read gives 502 FILE_STORE_UNAVAILABLE. With no configured bucket the v1 route gives 503 FILE_STORE_UNAVAILABLE.\n\n" +
				"File and image versions use Content-Disposition: attachment with the artifact's stored name. For an older version, Dispatch adds -v<number> before the last extension, as in report-v2.pdf. If the name has no period after its first character, Dispatch adds the suffix at the end, as in Makefile-v1 or .env-v1.\n\n" +
				"The response keeps the stored bytes and stored type unchanged, but versionAnswerType answers any JavaScript MIME type as text/plain; charset=utf-8. This includes every JavaScript type in the MIME Sniffing standard, even one part of a comma-separated list. With nosniff, a browser cannot run the upload as a script under the page policy's script-src 'self'.\n\n" +
				"For file or image bytes without ?download=true, Dispatch sends Cache-Control: private, max-age=31536000, immutable and the bytes' SHA-256 as ETag. The bytes of a version do not change and the route requires authentication. Document JSON and error responses carry no version cache header. A browser can still reuse a version response stored under a JavaScript type by an earlier build for the immutable cache lifetime above without contacting Dispatch. A ?download=true response requires revalidation before every use and receives text/plain; charset=utf-8 instead.\n\n" +
				"The web app's Download links use ?download=true. Only the exact value true selects a download. Every kind then uses Content-Disposition: attachment and Cache-Control: private, no-cache. A browser revalidates its copy so it can use the current name and version suffix. A document download is Markdown with Content-Type: text/markdown; charset=utf-8, not JSON. The download name gets .md if it has neither .md nor .markdown, ignoring case. A download gives the stored Markdown, as does a JSON read without ?blocks=true.\n\n" +
				"Use exactly ?blocks=true on a document JSON read to include its typed blocks. Each block gives the opening line's id, type, attributes, token and from and to byte offsets in the returned markdown. The response member blocks holds the list. Dispatch renders the version with this build, then returns its matching sha256 and size. An element this build cannot read gives 409 DOC_NEWER_CONTENT. Untyped blocks are not listed. Version blocks have zero references and no embedding because those values belong to the live document. Add task-identities=true to include block_id on plan_task blocks only: the graph address (artifact ref_key, #, and the block's id), followed by @ and the first version in which that block was present as a plan_task without interruption up to the requested version." +
				" At a cut a version made after the cut is 404, as JSON and as a download. as_of is an RFC 3339 time with an offset, which Dispatch rounds down to the microsecond: the cut. A malformed as_of, a cut later than the database's present time, and a second as_of are 400 INVALID_AS_OF. A read-only token that carries a cut reads at its own cut, and Dispatch then reads no as_of of the request. An answer at a cut names the cut in the Dispatch-As-Of header, in UTC with six fractional digits. At a cut the answer leaves out no member. Dispatch dates each write by the start of its transaction, and records no time at which a write committed. So a write that began before the cut and committed after it reads as made at its start. In a sample of production's access log, the write requests of 2026-11-16 to 2026-11-19, the longest took 47 s. Production's event log held an event 249 s older than an event with a lower id.",
		},
		{
			Method: "GET", Path: "/api/v1/references/questions", Auth: "any",
			Description: "The question map of one reference source's document: ?kind= one of artifact, ask, comment or message and ?id= that source's whole uuid or a unique prefix of 8 characters or more. Answers {document, questions}: document the uuid of the document the source's text belongs to - its own for a document version, the document an ask or a comment is written on or anchored to, its issue's spec for an issue message - and questions each `:::ask{#id}` block that document's latest version declares, by block id, with the whole id of the ask settlement made for it and that ask's `dispatch://` address, which is what a `#id` in the source's text names and the address its edge is stored under (empty for an ask on an agent conversation's document, which no address names). A block no ask is settled for yet is absent, and a document declaring none answers []. " +
				"A 200 read by a whole id carries a sealed ETag, `\"qm3.<base64url>\"`: an AES-256-GCM seal, under a key derived from DISPATCH_SIGNING_KEY, of the revision of each key the map is made of, which the database's triggers move at every write of it (migration 20261203165018_question_map_revisions and the nine trigger migrations after it, 20261203165019 to 20261203165027). " +
				"No ETag goes on a map that holds a copy whose source only its opening line names, on a read that meets a row in a shape no route writes (a copy whose source ask is on no document or missing, or a scope walk reading a comment or ask of another owner), on a read of kind=artifact by a whole id of a document that is not stored or that the reader may not see, which answers [] as a document declaring none does, on a read by an id prefix, or on a refusal. " +
				"Sending If-None-Match answers 304 Not Modified with the tag and no body, from one statement over the revision tables, only when it holds the tag of the caller's last answer, alone or in a comma-separated list of at most 8 entity tags compared weakly (RFC 9110 §13.1.2, with `*` read as no field), while no write of the map's document, of a document its copies are read from, of the owner's reply chains, primary spec, copies, removals or node visibility, or of the project's access has been made. A longer list reads the map, which answers 200 with a fresh tag. " +
				"A tag opens only for the reader, the source, the build and the Dispatch-Trees variant it was sealed for. Two reads of one state give two tags. " +
				"The map of an ask, a comment or a message carries Cache-Control: private, max-age=60 and Vary: Cookie on both 200 and 304, so a browser answers a repeat within the minute from its own cache, and only under the sign-in that read it; the map of a document (kind=artifact), which an event refreshes, and every refusal carry no cache header. " +
				"GET /api/v2/asks?source=<kind>:<id>, its /api/v2 successor, reads the same map and answers no ETag and no 304. " +
				"A source whose text belongs to no document - a direct message, an id nothing holds (an ask, comment or message id, or a kind=artifact id prefix; a whole kind=artifact id nothing holds answers [], as above) - and an ask, comment or message source whose document the reader may not see are 404 NOT_FOUND; a kind that is none of the four is 400 INVALID_KIND; a missing id is 400 INVALID_QUERY; an id prefix two sources carry is 409 ID_AMBIGUOUS." + noHistory,
		},
		{
			Method: "GET", Path: "/api/v1/control", Auth: "any", Scopes: []string{"person"},
			Description: "An unrelated description with <angle brackets> & an unchanged suffix.",
		},
	}
	if head {
		routes[0].Description = strings.Replace(routes[0].Description,
			"attachment naming the file's name, -v<number> before the extension for an older version (report-v2.pdf), and Cache-Control: private, max-age=31536000, immutable. With ?download=true the answer carries Content-Disposition: attachment with that name and Cache-Control: private, no-cache.",
			"attachment naming the file's name and -v<number> before the extension for an older version (report-v2.pdf). Successful answers carry Cache-Control: private, no-cache so each use revalidates the request's caller. Answers vary on Authorization, Cookie, X-Dispatch-User and X-Goog-IAP-JWT-Assertion, beside their other Vary fields. Caller-bearing errors carry private, no-store unless they already prohibit storage. With ?download=true the answer carries Content-Disposition: attachment with that name.", 1)
		routes[1].Description = strings.Replace(routes[1].Description,
			"attachment naming the artifact's name, -v<number> before the extension for an older version (report-v2.pdf), and Cache-Control: private, max-age=31536000, immutable. With ?download=true every kind answers Content-Disposition: attachment with that name and Cache-Control: private, no-cache,",
			"attachment naming the artifact's name and -v<number> before the extension for an older version (report-v2.pdf). Successful answers carry Cache-Control: private, no-cache so each use revalidates the request's caller. With ?download=true every kind answers Content-Disposition: attachment with that name,", 1)
		routes[1].Description = strings.Replace(routes[1].Description,
			"For file or image bytes without ?download=true, Dispatch sends Cache-Control: private, max-age=31536000, immutable and the bytes' SHA-256 as ETag. The bytes of a version do not change and the route requires authentication. Document JSON and error responses carry no version cache header. A browser can still reuse a version response stored under a JavaScript type by an earlier build for the immutable cache lifetime above without contacting Dispatch.",
			"For file or image bytes without ?download=true, Dispatch sends the bytes' SHA-256 as ETag. The bytes of a version do not change, but its caller metadata is private and requires revalidation. Answers vary on Authorization, Cookie, X-Dispatch-User and X-Goog-IAP-JWT-Assertion, beside their other Vary fields. Caller-bearing errors carry private, no-store unless they already prohibit storage. A browser can still reuse a version response stored under a JavaScript type by an earlier build for that response's immutable cache lifetime without contacting Dispatch.", 1)
		routes[2].Description = strings.Replace(routes[2].Description,
			"The map of an ask, a comment or a message carries Cache-Control: private, max-age=60 and Vary: Cookie on both 200 and 304, so a browser answers a repeat within the minute from its own cache, and only under the sign-in that read it; the map of a document (kind=artifact), which an event refreshes, and every refusal carry no cache header.",
			"All maps, including kind=artifact, carry Cache-Control: private, no-cache on 200 and 304 so each use revalidates the request's caller. All answers vary on Authorization, Cookie, X-Dispatch-User and X-Goog-IAP-JWT-Assertion, beside their other Vary fields. Caller-bearing refusals carry private, no-store unless they already prohibit storage.", 1)
	}
	return routes
}

func TestV1CatalogComparisonPermitsOnlyApprovedPrefixes(t *testing.T) {
	t.Parallel()
	body := func(routes []v1SameCatalogFixtureRoute) []byte {
		t.Helper()
		encoded, err := json.Marshal(struct {
			Docs   string                      `json:"docs"`
			Routes []v1SameCatalogFixtureRoute `json:"routes"`
		}{Docs: "skills/using-dispatch/SKILL.md", Routes: routes})
		if err != nil {
			t.Fatal(err)
		}
		return append(encoded, '\n')
	}
	base, head := body(v1SameCatalogFixture(false)), body(v1SameCatalogFixture(true))
	cases := []struct {
		name       string
		base, head []byte
		want       bool
	}{
		{name: "approved-prefixes", base: base, head: head, want: true},
		{name: "reverse-is-not-approved", base: head, head: base},
		{name: "raw-base-equals-base", base: base, head: base},
		{name: "base-that-holds-the-prefixes-equals-head", base: head, head: head, want: true},
		{name: "base-that-holds-the-prefixes-unrelated-byte", base: head, head: bytes.Replace(head, []byte("An unrelated"), []byte("an unrelated"), 1)},
		{name: "base-that-holds-the-prefixes-trailing-byte", base: head, head: append(bytes.Clone(head), ' ')},
		{name: "unrelated-byte", base: base, head: bytes.Replace(head, []byte("An unrelated"), []byte("an unrelated"), 1)},
		{name: "trailing-byte", base: base, head: append(bytes.Clone(head), ' ')},
		{name: "html-encoding", base: base, head: bytes.Replace(head, []byte(`\u003cnumber\u003e`), []byte("<number>"), 1)},
	}
	for index := range 3 {
		baseRoutes, headRoutes := v1SameCatalogFixture(false), v1SameCatalogFixture(true)
		path := baseRoutes[index].Path
		headRoutes[index].Description = strings.TrimSuffix(headRoutes[index].Description, ".") + "!"
		cases = append(cases, struct {
			name       string
			base, head []byte
			want       bool
		}{name: "suffix-" + path, base: base, head: body(headRoutes)})
		partBase := v1SameCatalogFixture(true)
		partBase[index] = v1SameCatalogFixture(false)[index]
		for _, other := range []struct {
			name string
			head []byte
		}{{"head", head}, {"itself", body(partBase)}} {
			cases = append(cases, struct {
				name       string
				base, head []byte
				want       bool
			}{name: "base-without-one-prefix-against-" + other.name + "-" + path, base: body(partBase), head: other.head})
		}
		for _, side := range []string{"base", "head", "both", "holding-head", "holding-both"} {
			for _, mutation := range []string{"third-prefix", "missing-route", "duplicate-route", "wrong-method", "repeated-prefix", "missing-prefix"} {
				baseRoutes, headRoutes = v1SameCatalogFixture(false), v1SameCatalogFixture(true)
				mutate := func(routes []v1SameCatalogFixtureRoute) []v1SameCatalogFixtureRoute {
					switch mutation {
					case "third-prefix":
						routes[index].Description = "X" + routes[index].Description[1:]
					case "missing-route":
						return append(routes[:index], routes[index+1:]...)
					case "duplicate-route":
						return append(routes, routes[index])
					case "wrong-method":
						routes[index].Method = "POST"
					case "repeated-prefix":
						routes[index].Description += " " + routes[index].Description
					case "missing-prefix":
						routes[index].Description = " This route keeps no history and answers the present only."
					}
					return routes
				}
				if strings.HasPrefix(side, "holding-") {
					baseRoutes = v1SameCatalogFixture(true)
				}
				if side != "head" && side != "holding-head" {
					baseRoutes = mutate(baseRoutes)
				}
				if side != "base" {
					headRoutes = mutate(headRoutes)
				}
				cases = append(cases, struct {
					name       string
					base, head []byte
					want       bool
				}{name: mutation + "-" + side + "-" + path, base: body(baseRoutes), head: body(headRoutes)})
			}
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			originalBase, originalHead := bytes.Clone(tc.base), bytes.Clone(tc.head)
			if got := v1SameCatalogEquivalent(tc.base, tc.head); got != tc.want {
				t.Errorf("catalog comparison = %t, want %t", got, tc.want)
			}
			if !bytes.Equal(tc.base, originalBase) || !bytes.Equal(tc.head, originalHead) {
				t.Error("catalog comparison changed a raw response body")
			}
		})
	}
}
