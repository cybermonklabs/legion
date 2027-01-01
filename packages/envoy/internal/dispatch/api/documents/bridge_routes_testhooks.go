//go:build testhooks

package documents

import "net/http"

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type DocumentSocketForTest = DocumentSocket

const PremortemConvertRouteForTest = http.MethodPost + " /api/v1/issues/{key}/artifacts/{slug}/premortem-convert"

type ResidentRoomsForTest = residentRooms

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var PreparedArtifactUploadForTest = preparedArtifactUpload

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
