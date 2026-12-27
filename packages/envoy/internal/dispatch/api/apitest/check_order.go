package apitest

import (
	"fmt"
	"net/http"
)

// CheckOrderFixture names the rows that CheckOrderCases addresses, on a deployment that holds no private project and
// sets no model for Rewrite and Define.
type CheckOrderFixture struct {
	Person, Other string // two people who see every row
	Document      string // the id of a project's document with one version
	Removable     string // the id of an issue's document that nobody has used, which a delete removes
	Search        string // the id of a search that Person made
}

// CheckOrderCase is a list of requests that are sent in order. Each request breaks two rules, or repeats an earlier one
// under its key, so its answer tells which check ran first.
type CheckOrderCase struct {
	Name     string
	Requests []CheckOrderRequest
}

// CheckOrderRequest is one request of a CheckOrderCase and the answer that it gets.
type CheckOrderRequest struct {
	Method, Path string
	ContentType  string // application/json where it is empty
	Body         string
	Login        string // the signed-in person, or empty for the deployment's agent token
	Key          string // the Idempotency-Key, or empty for none

	Status   int
	Code     string // the refusal's code, or empty for a success
	NamesKey bool   // whether the answer carries the key in its Idempotency-Key header
	Replayed bool   // whether the answer is the one that the case's first request under Key got, byte for byte
}

func (r CheckOrderRequest) answers(status int, code string) CheckOrderRequest {
	r.Status, r.Code = status, code
	return r
}

func (r CheckOrderRequest) under(key string) CheckOrderRequest {
	r.Key, r.NamesKey = key, true
	return r
}

func (r CheckOrderRequest) underAMalformedKey() CheckOrderRequest {
	r.Key, r.NamesKey = "a key that holds spaces", false
	return r.answers(http.StatusBadRequest, "KEY_INVALID")
}

// underAnIgnoredKey sends key on a route that takes none.
func (r CheckOrderRequest) underAnIgnoredKey(key string) CheckOrderRequest {
	r.Key = key
	return r
}

func (r CheckOrderRequest) repeated() CheckOrderRequest {
	r.Replayed = true
	return r
}

func (r CheckOrderRequest) as(login string) CheckOrderRequest {
	r.Login = login
	return r
}

func checkOrderUpload(name, content string) string {
	const boundary = "\r\n--check-order"
	return "--check-order\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\n" + name +
		boundary + "\r\nContent-Disposition: form-data; name=\"file\"; filename=\"" + name + "\"\r\nContent-Type: text/plain\r\n\r\n" + content +
		boundary + "--\r\n"
}

// CheckOrderCases lists the requests, for a caller who sees every row.
func CheckOrderCases(rows CheckOrderFixture) []CheckOrderCase {
	const (
		missing    = "00000000-0000-4000-8000-0000000c0de0"
		notAnID    = "no-id-at-all"
		badSession = "no%20session"
		multipart  = "multipart/form-data; boundary=check-order"
		readOne    = `{"read_version":1}`
		agent      = `{"kind":"session","id":"check-order-agent"}`
	)
	var cases []CheckOrderCase
	add := func(name string, requests ...CheckOrderRequest) {
		cases = append(cases, CheckOrderCase{Name: name, Requests: requests})
	}
	send := func(method, path, body string) CheckOrderRequest {
		return CheckOrderRequest{Method: method, Path: path, Body: body, Login: rows.Person}
	}

	mark := func(document string) CheckOrderRequest {
		return send(http.MethodPatch, "/api/v2/me/marks/document/"+document, readOne)
	}
	add("a mark of a missing document under a malformed key", mark(missing).underAMalformedKey())
	add("a mark of a missing document under a key of another request",
		mark(rows.Document).under("check-order-mark").answers(http.StatusOK, ""),
		mark(missing).under("check-order-mark").answers(http.StatusUnprocessableEntity, "KEY_REUSED"))
	unmarked := mark(missing).under("check-order-missing-mark").answers(http.StatusNotFound, "ARTIFACT_NOT_FOUND")
	add("a repeated mark of a missing document", unmarked, unmarked.repeated())

	removal := send(http.MethodDelete, "/api/v2/artifacts/"+rows.Removable, "").under("check-order-removal").answers(http.StatusNoContent, "")
	add("a repeated delete of a removed document", removal, removal.repeated())

	kept := func(version string) CheckOrderRequest {
		return send(http.MethodDelete, "/api/"+version+"/artifacts/"+rows.Document, "").answers(http.StatusBadRequest, "ARTIFACT_PROJECT_DOCUMENT")
	}
	add("v1: a delete of a project's document under a key that the route does not take",
		kept("v1").underAnIgnoredKey("a key that holds spaces"), kept("v1").underAnIgnoredKey("check-order-project-document-v1"))
	add("v2: a delete of a project's document under a malformed key", kept("v2").underAMalformedKey())
	refusal := kept("v2").under("check-order-project-document-v2")
	add("v2: a repeated delete of a project's document that a person has read", refusal, refusal.repeated())

	for _, version := range []string{"v1", "v2"} {
		opened := func(search string) CheckOrderRequest {
			return send(http.MethodPost, "/api/"+version+"/search-records/"+search+"/opened-hits", `{"kind":"issue","id":"NONE-1","rank":1}`)
		}
		others := opened(rows.Search).as(rows.Other).under("check-order-others-search-"+version).answers(http.StatusForbidden, "SEARCH_RECORD_NOT_YOURS")
		add(version+": a repeated hit of another person's search", others, others.repeated())
		unstored := opened(missing).under("check-order-missing-search-"+version).answers(http.StatusNotFound, "SEARCH_RECORD_NOT_FOUND")
		add(version+": a repeated hit of a missing search", unstored, unstored.repeated())

		upload := func(session, content string) CheckOrderRequest {
			request := send(http.MethodPost, "/api/"+version+"/agents/"+session+"/artifacts", checkOrderUpload("check-order-"+version+".txt", content))
			request.ContentType = multipart
			return request
		}
		add(version+": an upload to a malformed session under a malformed key", upload(badSession, "One.").underAMalformedKey())
		refused := upload(badSession, "One.").under("check-order-bad-session-"+version).answers(http.StatusBadRequest, "INVALID_SESSION_ID")
		add(version+": a repeated upload to a malformed session", refused, refused.repeated())
		unreadable := upload(badSession, "").under("check-order-unreadable-"+version).answers(http.StatusBadRequest, "INVALID_SESSION_ID")
		unreadable.ContentType = "multipart/form-data"
		if version == "v2" {
			unreadable.Code = "INVALID_BODY"
		}
		add(version+": an upload without a boundary to a malformed session", unreadable)
		first := upload("check-order-agent", "One.").under("check-order-upload-"+version).answers(http.StatusCreated, "")
		add(version+": a repeated upload after a newer version", first,
			upload("check-order-agent", "Two.").answers(http.StatusCreated, ""), first.repeated())

		for _, source := range []string{"ask_id", "document"} {
			add(version+": a definition of a missing "+source+" without a model",
				send(http.MethodPost, "/api/"+version+"/definitions", fmt.Sprintf(`{%q:%q,"words":["store"]}`, source, missing)).
					answers(http.StatusServiceUnavailable, "DEFINE_NO_MODEL"))
		}
	}

	for _, post := range []struct{ kind, code, input string }{
		{"comments", "COMMENT_NOT_FOUND", "MENTION_INPUT"},
		{"messages", "MESSAGE_NOT_FOUND", "MESSAGE_INPUT"},
	} {
		path := "/api/v1/" + post.kind + "/" + notAnID + "/deliveries"
		add(post.kind+": a delivery of an id that is no UUID",
			send(http.MethodPost, path, `{"delivery":"steer"}`).answers(http.StatusNotFound, post.code),
			send(http.MethodPost, path, `{"delivery":"by hand"}`).answers(http.StatusBadRequest, post.input))
	}
	message := "/api/v1/messages/" + notAnID
	add("messages: a reply to an id that is no UUID",
		send(http.MethodPost, message+"/reply", `{"actor":`+agent+`,"attempt":1,"body":"An answer."}`).as("").
			answers(http.StatusNotFound, "MESSAGE_NOT_FOUND"),
		send(http.MethodPost, message+"/reply", `{"actor":`+agent+`,"attempt":1}`).as("").
			answers(http.StatusForbidden, "REPLY_FORBIDDEN"))
	add("messages: an accept of an id that is no UUID",
		send(http.MethodPost, message+"/deliveries/1/accept", `{"actor":`+agent+`}`).as("").
			answers(http.StatusNotFound, "MESSAGE_NOT_FOUND"))

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		follower := func(parent, body string) CheckOrderRequest {
			return send(method, parent+missing+"/followers/check-order-never-seen", body)
		}
		for _, parent := range []string{"/api/v1/asks/", "/api/v1/comments/"} {
			add(method+" of a follower of a missing row, "+parent,
				follower(parent, `{`).as("").answers(http.StatusBadRequest, "INVALID_JSON"),
				follower(parent, `{}`).as("").answers(http.StatusBadRequest, "ACTOR_KIND"),
				follower(parent, `{"actor":`+agent+`}`).as("").answers(http.StatusForbidden, "FOLLOWER_FORBIDDEN"),
				follower(parent, "").answers(http.StatusNotFound, "NOT_FOUND"))
		}
		add(method+" of a follower of a missing row, /api/v2/asks/",
			follower("/api/v2/asks/", `{"actor":`+agent+`}`).as("").answers(http.StatusNotFound, "ASK_NOT_FOUND"),
			follower("/api/v2/asks/", "").answers(http.StatusNotFound, "ASK_NOT_FOUND"))
	}
	return cases
}
