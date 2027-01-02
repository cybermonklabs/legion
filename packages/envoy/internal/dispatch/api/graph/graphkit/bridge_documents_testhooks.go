//go:build testhooks

package graphkit

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func BlockPlacementAmbiguousForTest(v *BlockPlacement) bool { return v.Ambiguous }

type BlockPlacementForTest = BlockPlacement

func BlockPlacementPrefixForTest(v *BlockPlacement) string { return v.Prefix }

func BlockPlacementUnplacedForTest(v *BlockPlacement) bool { return v.Unplaced }

var ContainerIndexPlaceForTest = (*containerIndex).place

var ContainerPlacementsForTest = ContainerPlacements

var ContainerPrefixForTest = containerPrefix

var LineStartForTest = lineStart

var NewContainerIndexForTest = newContainerIndex

const PlacementWorkMaxForTest = PlacementWorkMax

var RangedPrefixForTest = rangedPrefix

var StoredMarkdownForTest = storedMarkdown
