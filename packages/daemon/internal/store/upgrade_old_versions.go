package store

// sOldVersions are the migration versions of 6ca8f1c4, ascending: versions6ca8f1c4 as ints, so the
// conversion, the downgrade and the rollback read one list.
var sOldVersions = func() []int {
	versions := make([]int, len(versions6ca8f1c4))
	for i, version := range versions6ca8f1c4 {
		versions[i] = int(version)
	}
	return versions
}()
