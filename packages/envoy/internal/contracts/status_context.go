package contracts

import (
	"encoding/json"
	"strconv"
	"strings"
)

// statusContextAnswer is GitHub's answer to the repair's one GraphQL read of a status context
// (Commit.status.context(name:)), as far as it is read.
type statusContextAnswer struct {
	Data *struct {
		Repository *struct {
			Object *struct {
				Status *struct {
					Context *struct {
						Context     string `json:"context"`
						State       string `json:"state"`
						Description string `json:"description"`
						TargetURL   string `json:"targetUrl"`
						CreatedAt   string `json:"createdAt"`
						Creator     *struct {
							Typename   string `json:"__typename"`
							Login      string `json:"login"`
							DatabaseID *int64 `json:"databaseId"`
						} `json:"creator"`
					} `json:"context"`
				} `json:"status"`
			} `json:"object"`
		} `json:"repository"`
	} `json:"data"`
}

// DecodeStatusContextAnswer reads body, GitHub's answer to the GraphQL read of one status context,
// as the newest status of that context: its context, state (lower case, as REST spells it),
// description, target URL, creation time and creator. A Bot creator's login gets "[bot]" where it
// lacks it, as REST's creator.login and a webhook's sender.login name it; a null creator, or one
// with no databaseId, is an unknown creator ("" and ""). ok is false for an answer that names no
// such context (a null at any level) or that does not decode. Owner, Repo, Number and SHA are the
// caller's to fill: the answer names none of them. Dispatch's intake and the listener's fold both
// read a repair answer of a status through it.
func DecodeStatusContextAnswer(body []byte) (StatusObservation, bool) {
	var answer statusContextAnswer
	if json.Unmarshal(body, &answer) != nil || answer.Data == nil || answer.Data.Repository == nil ||
		answer.Data.Repository.Object == nil || answer.Data.Repository.Object.Status == nil ||
		answer.Data.Repository.Object.Status.Context == nil {
		return StatusObservation{}, false
	}
	context := answer.Data.Repository.Object.Status.Context
	if context.Context == "" || context.State == "" || context.CreatedAt == "" {
		return StatusObservation{}, false
	}
	obs := StatusObservation{
		Context: context.Context, State: strings.ToLower(context.State), CreatedAt: context.CreatedAt,
		URL: context.TargetURL, Description: context.Description,
	}
	if creator := context.Creator; creator != nil && creator.DatabaseID != nil && creator.Login != "" {
		obs.CreatorLogin, obs.CreatorID = creator.Login, strconv.FormatInt(*creator.DatabaseID, 10)
		if creator.Typename == "Bot" && !strings.HasSuffix(creator.Login, "[bot]") {
			obs.CreatorLogin += "[bot]"
		}
	}
	return obs, true
}
