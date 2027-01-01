//go:build testhooks

package documents

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type DocumentSocketForTest = DocumentSocket

const PremortemConvertRouteForTest = premortemConvertRoute

type ResidentRoomsForTest = residentRooms

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var PreparedArtifactUploadForTest = preparedArtifactUpload

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
