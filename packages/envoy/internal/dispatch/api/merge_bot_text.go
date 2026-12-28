package api

func mergeBotGroupText(group *mergeBotGroupV2) []*string {
	var texts []*string
	for i := range group.Members {
		texts = append(texts, &group.Members[i].Rank.Unread)
	}
	for i := range group.LeftOut {
		row := &group.LeftOut[i]
		texts = append(texts, &row.Check, &row.Fact, &row.Rank.Unread)
	}
	return texts
}

func mergeBotShadowText(report *mergeBotShadowV2) []*string {
	var texts []*string
	for i := range report.Groups {
		texts = append(texts, mergeBotGroupText(&report.Groups[i])...)
	}
	for i := range report.Outcomes {
		texts = append(texts, report.Outcomes[i].Test)
	}
	for i := range report.Runs {
		run := &report.Runs[i]
		for j := range run.Members {
			if run.Members[j].Outcome != nil {
				texts = append(texts, run.Members[j].Outcome.Test)
			}
		}
		if run.Cause != nil {
			for j := range run.Cause.Tests {
				texts = append(texts, &run.Cause.Tests[j])
			}
		}
		for j := range run.Differences {
			texts = append(texts, &run.Differences[j].GitHub, &run.Differences[j].Bot, &run.Differences[j].Reason)
		}
	}
	return texts
}

func mergeBotStagingText(report *mergeBotStagingsV2) []*string {
	var texts []*string
	for i := range report.Stagings {
		row := &report.Stagings[i]
		for j := range row.Members {
			texts = append(texts, &row.Members[j].Rank.Unread)
		}
		for j := range row.Left {
			texts = append(texts, &row.Left[j].Test, &row.Left[j].Comment)
		}
		for j := range row.Retried {
			texts = append(texts, &row.Retried[j])
		}
		for j := range row.Cancels {
			texts = append(texts, &row.Cancels[j].Work)
		}
		for j := range row.Pushes {
			for k := range row.Pushes[j].Retry {
				texts = append(texts, &row.Pushes[j].Retry[k].Target, &row.Pushes[j].Retry[k].Key)
			}
		}
	}
	return texts
}

// mergeBotStagingCauses are the texts of the departures in named. A line of the merge window among them names issues with
// their board ranks: the one of each pull request in it, and the one that lends its rank.
func mergeBotStagingCauses(report *mergeBotStagingsV2, named map[mergeBotDeparture][]int) []*string {
	var texts []*string
	for i := range report.Stagings {
		row := &report.Stagings[i]
		for j := range row.Left {
			left := &row.Left[j]
			if _, may := named[mergeBotDeparture{row.ID, left.Number, left.Head}]; may {
				texts = append(texts, &left.Test)
			}
		}
	}
	return texts
}
