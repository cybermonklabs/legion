package api

// askProbes are the probes of the routes of itemCheckedFirst in this file's group (itemProbe).
// The open of an ask names unlistedPerson, who reads the public project and not the private one,
// so its probe reaches the read of the issue's project the recipient check makes before the
// issue's lock.
var askProbes = map[string]itemProbe{
	"PATCH /api/v1/asks/{id}":         {body: `{"urgency":"high"}`},
	"POST /api/v1/asks/{id}/answer":   {body: `{"selected":["Yes"],"expected_edited_at":null}`},
	"PUT /api/v1/asks/{id}/asked-of":  {body: `{"asked_of":"` + unlistedPerson + `"}`},
	"POST /api/v1/asks/{id}/resolve":  {body: `{"kind":"resolved","reason":"Settled elsewhere."}`},
	"PUT /api/v1/me/asks/{id}/snooze": {body: `{"snoozed_until":"2099-01-01T00:00:00Z"}`},
	"PUT /api/v2/asks/{id}/state":     {body: `{"state":"resolved","reason":"Settled elsewhere."}`},
	"POST /api/v1/issues/{key}/asks":  {body: `{"question":"Which way now?","asked_of":"` + unlistedPerson + `"}`},
}
