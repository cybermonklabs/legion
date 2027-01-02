
// TestTheCommentListHoldsTheMessagesOfAnIssue: each message that GET /api/v2/issues/{key}/messages gives, a first one and a reply,
// stands in the list with its id and its text, in its place by the time of writing.
func TestTheCommentListHoldsTheMessagesOfAnIssue(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	messages := "/api/v2/issues/" + f.issue + "/messages"
	send := func(name string, body map[string]any) {
		t.Helper()
		f.hold(name, testserver.CreatedID(t, apitest.AsOfWrite(t, f.rig.Handler, http.MethodPost, messages, body, "ana")))
	}
	send("a message", map[string]any{"body": "Is it dry?"})
	f.write(t, "written between", "ben", map[string]any{"body": "Not before noon."})
	send("its answer", map[string]any{"body": "It is dry now.", "in_reply_to": f.ids["a message"]})
	type message struct {
		ID      string    `json:"id"`
		Body    string    `json:"body"`
		Replies []message `json:"replies"`
	}
	threads := apitest.DecodeBody[struct {
		Items []message `json:"items"`
	}](t, apitest.DispatchRequest(t, f.rig.Handler, http.MethodGet, messages, nil, "ana")).Items
	if len(threads) != 1 || len(threads[0].Replies) != 1 {
		t.Fatalf("the messages of the issue: %+v, want one thread with one reply", threads)
	}
	page := f.page(t, f.address(""))
	if names := f.named(page.Items); !slices.Equal(names[len(names)-3:], []string{"a message", "written between", "its answer"}) {
		t.Errorf("the list ends with %q, want the message, the comment written after it, and the answer", names)
	}
	for _, sent := range []message{threads[0], threads[0].Replies[0]} {
		if index := slices.IndexFunc(page.Items, func(item map[string]any) bool { return item["id"] == sent.ID }); index < 0 || page.Items[index]["body"] != sent.Body {
			t.Errorf("the message %s with the text %q does not stand in the list", sent.ID, sent.Body)
		}
	}
}
