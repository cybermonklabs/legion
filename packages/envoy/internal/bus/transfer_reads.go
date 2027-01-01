package bus

// TransferReads is the API for the reads of the records of sessions' moves (native.TransfersBucket). The
// server answers each on an address under TransferReplyPrefix.
func TransferReads(client *Client) JetStreamAPI {
	return transferReads(client, repliesUnder(TransferReplyPrefix))
}

// TransferReadsOnOwnInbox is TransferReads for an edge listener, whose grant does not reach
// TransferReplyPrefix and which alone sees its inbox.
func TransferReadsOnOwnInbox(client *Client) JetStreamAPI {
	return transferReads(client, repliesOnOwnInbox)
}

func transferReads(client *Client, replies replyPrefix) JetStreamAPI {
	return JetStreamAPI{Requests: wholeListRequests{ownReplyRequests{client: client, replies: replies}}}
}
