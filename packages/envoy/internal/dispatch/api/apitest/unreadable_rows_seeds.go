//go:build testhooks

package apitest

import (
	"testing"
)

const (
	UnreadableRowEdited  = "Edited by a caller who may not read it."
	UnreadableRowReason  = "Settled in the thread."
	UnreadableRowRetract = "The run was against the wrong commit."
	UnreadableRowDecline = "Not mine to answer."
)

const UnreadableRowConversation = "session-c0de00000000f11e"

const UnreadableRowSesPub, UnreadableRowSesPubOwner = "ses_pub_unlisted", "ses_pub_owner"

type UnreadableRowSeed = func(t *testing.T, place UnreadableRowPlace) (id, ifMatch string)

type UnreadableRowSeeded struct{ Id, IfMatch string }

type UnreadableRowPlaces struct{ Private, Public, Pod UnreadableRowSeeded }

type UnreadableRowShortIDs struct{ Readable, Hidden string }

const UnreadableRowOwnerAuthor = `{"kind":"user","id":"` + BrokerTestPerson + `"}`

var (
	UnreadableRowCommentRoutes = []string{
		"PATCH /api/v1/comments/{id}", "DELETE /api/v1/comments/{id}", "POST /api/v1/comments/{id}/resolve", "POST /api/v1/comments/{id}/accept",
		"POST /api/v1/comments/{id}/reject", "POST /api/v1/comments/{id}/reopen", "PATCH /api/v2/comments/{id}", "DELETE /api/v2/comments/{id}",
		"PUT /api/v2/comments/{id}/state resolved", "PUT /api/v2/comments/{id}/state accepted", "PUT /api/v2/comments/{id}/state rejected",
		"PUT /api/v2/comments/{id}/state open", "PUT /api/v2/comments/{id}/decision",
	}
	UnreadableRowAskRoutes = []string{
		"PATCH /api/v1/asks/{id}", "POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/resolve", "POST /api/v1/asks/{id}/decline",
		"PUT /api/v1/asks/{id}/asked-of", "PATCH /api/v2/asks/{id} question", "PATCH /api/v2/asks/{id} asked_of",
		"PUT /api/v2/asks/{id}/state answered", "PUT /api/v2/asks/{id}/state resolved", "PUT /api/v2/asks/{id}/state retracted",
		"PUT /api/v2/asks/{id}/state declined",
	}
	UnreadableRowMessageRoutes = []string{"PATCH /api/v1/messages/{id}", "DELETE /api/v1/messages/{id}", "PATCH /api/v2/messages/{id}", "DELETE /api/v2/messages/{id}"}
)

const (
	UnreadableRowBetweenParties = "of a direct message between the owner and a session"
	UnreadableRowOnFile         = "on an agent's conversation file"
)
