//go:build testhooks

package graphkit

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func BlockPlacementAmbiguousForTest(v *blockPlacement) bool { return v.ambiguous }

type BlockPlacementForTest = blockPlacement

func BlockPlacementPrefixForTest(v *blockPlacement) string { return v.prefix }

func BlockPlacementUnplacedForTest(v *blockPlacement) bool { return v.unplaced }

var ContainerIndexPlaceForTest = (*containerIndex).place

var ContainerPlacementsForTest = containerPlacements

var ContainerPrefixForTest = containerPrefix

var LineStartForTest = lineStart

var NewContainerIndexForTest = newContainerIndex

const PlacementWorkMaxForTest = placementWorkMax

var RangedPrefixForTest = rangedPrefix
