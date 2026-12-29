package main

var _ = declareSettingGroup(settingGroup{
	Order: 1250,
	Settings: []setting{
		{Name: "DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE", Required: "no",
			Description: "Path of a file of frozen answers of production's search, one JSON line a question (`project`, `words` and `reads`, each read's `answer` the whole JSON `GET /api/v1/search/results` answered), for the card harness (`packages/envoy/scripts/card-questions.sh`) alone and never a real deployment. A card's seeding search, its first search with the question's own words, of a question the file holds takes the question's next read in turn, the n-th such search taking read ((n - 1) mod the question's reads) + 1, answers only after that read's `took_ms`, and logs which read it served the run; a seeding search of a question it does not hold fails the run, and every other search, a later one with the same words included, is the local one. A line with no words or no read, a degraded read, a read whose `took_ms` is below zero and a question named twice are refused at boot. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
