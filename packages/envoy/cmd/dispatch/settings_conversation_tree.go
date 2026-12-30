package main

var _ = declareSettingGroup(settingGroup{
	Order: 107,
	Settings: []setting{
		{Name: "DISPATCH_CONVERSATION_TREE", Default: "`on`", Required: "no",
			Description: "`off` turns the issue page's conversation tree off for every reader without a new image: `/auth/whoami` answers `conversation_tree_off: true`, and the page draws today's Conversation page, views and no Threads tab unless its address holds `?conversation=tree` (or `?threads=1`, which still shows the Threads tab). A page already open reads it when it next reads `/auth/whoami`. Unset, empty or `on` leaves the tree on. Any other value refuses startup."},
	},
})
