package main

var _ = declareSettingGroup(settingGroup{
	Order: 93,
	Settings: []setting{
		{Name: "DISPATCH_TEXT_TREE_FILL", Default: "`on`", Required: "no",
			Description: "`on` starts the display tree fill (`texttreefill.Run`, lease `text-tree-fill`), which stores in `text_trees` the display tree, at this build's display parser version, of each text that has none and was created in the 30 days before the fill began, but of no document version (a read of a document version or of an older text that finds no tree stores the one it makes, unless it is a read at a past time or holds a database connection), resting after each batch as long as the batch ran, and once that fill has finished drops the partitions of `text_trees` that hold only versions below this build's and the most recently started other build's, detaching each concurrently and dropping it, which reads none of its rows; while that other build is not known (none is recorded, or it is a release that records no version), or while a process of a build with no recorded version is in the fleet, it keeps the two newest table versions too. `off` defers both: the process takes no lease of the fill's, stores no tree of the fill's, drops none and moves no cursor, and logs `dispatch: the display tree fill is deferred; this process fills and drops no display tree` once at boot. With the fill on or off, a read of a text with no stored tree at this build's version still answers it from the markdown. That read stores the tree it makes unless it is a read at a past time or holds a database connection. A later process with the setting `on` takes the fill up at the cursor it reached. Read once at boot; any other value refuses startup."},
	},
})
