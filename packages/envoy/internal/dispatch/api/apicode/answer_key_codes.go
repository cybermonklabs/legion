package apicode

import "net/http"

// The refusals of a keyed answer on a delivery reply route (INFRA-204, "One answer"). Dispatch
// recomputes the answer key from the delivery's grant and stores at most one reply for it.
var (
	// AnswerKeyMismatch refuses a keyed reply from a writer the grant admits, to the grant's own
	// origin, whose answer_key differs from the key Dispatch derives. Nothing is stored and no
	// stored answer is returned.
	AnswerKeyMismatch = both("ANSWER_KEY_MISMATCH", http.StatusUnprocessableEntity, "The answer_key differs from the key Dispatch derives from the delivery's original recipient, delivery, route and origin. Nothing is stored and no stored answer is returned.")
	// AnswerKeyOtherTarget refuses a keyed reply whose key already holds an answer at another
	// destination.
	AnswerKeyOtherTarget = both("ANSWER_KEY_OTHER_TARGET", http.StatusConflict, "The answer key already holds an answer at another destination. Nothing is stored.")
	// AnswerPostDeleted refuses a keyed reply whose first answer was deleted: the key keeps that
	// answer, so no second one is stored.
	AnswerPostDeleted = both("ANSWER_POST_DELETED", http.StatusGone, "The first answer stored for this answer key was deleted. The key keeps it, so no other answer is stored.")
)

var (
	// AnswerKeyDiffers is a keyed reply whose answer_key is not the grant's derived key.
	AnswerKeyDiffers = Condition{"answer key that differs from the delivery's grant"}
	// AnswerKeyElsewhere is a keyed reply whose key holds an answer at another destination.
	AnswerKeyElsewhere = Condition{"answer key that holds an answer at another destination"}
	// AnswerFirstPostDeleted is a keyed reply whose first stored answer was deleted.
	AnswerFirstPostDeleted = Condition{"answer key whose first answer was deleted"}
)
