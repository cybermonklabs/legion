package accesswire

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// MaxWait is the longest wait that Judge answers. A longer one would bring a removal to the
// follower too late, so Judge shortens it.
const MaxWait = 2 * time.Second

// ErrOtherQuestion says that Dispatch has signed an answer, but to another question.
var ErrOtherQuestion = errors.New("access list: the answer is to another question")

// Question asks for the list. Challenge is random and used once, so no earlier answer passes for
// one to this question. Record is that of the list which the follower applied last.
type Question struct {
	Challenge string `json:"challenge"`
	Record    Record `json:"record,omitzero"`
}

// NewQuestion asks for the list with a new challenge. held is the zero Record where the follower
// holds no list.
func NewQuestion(held Record) Question {
	return Question{Challenge: rand.Text(), Record: held}
}

// Answer is Dispatch's answer to one question. Signed is a compact ES256 JWS over the challenge,
// how long to wait until the next question, and either the list's record or that the list is
// unknown. List is the list's bytes under gzip, and stands there only where the question's record
// has another hash.
type Answer struct {
	Signed string `json:"signed"`
	List   []byte `json:"list,omitempty"`
}

type answerClaims struct {
	Challenge string `json:"challenge"`
	Record    Record `json:"record,omitzero"`
	Unknown   bool   `json:"unknown,omitempty"`
	WaitMS    int64  `json:"wait_ms"`
}

// Answer answers question with the list whose bytes are body and whose number is number. It sends
// the bytes only where the question's record has another hash, and it signs also where nothing has
// changed.
func (s Signer) Answer(question Question, number int64, body []byte, wait time.Duration) (Answer, error) {
	record, err := s.Record(number, body)
	if err != nil {
		return Answer{}, err
	}
	signed, err := s.signAnswer(answerClaims{Challenge: question.Challenge, Record: record, WaitMS: wait.Milliseconds()})
	if err != nil {
		return Answer{}, err
	}
	if question.Record.hash == record.hash {
		return Answer{Signed: signed}, nil
	}
	list, err := pack(body)
	if err != nil {
		return Answer{}, err
	}
	return Answer{Signed: signed, List: list}, nil
}

// Unknown answers question where Dispatch cannot know that its list is the newest.
func (s Signer) Unknown(question Question, wait time.Duration) (Answer, error) {
	signed, err := s.signAnswer(answerClaims{Challenge: question.Challenge, Unknown: true, WaitMS: wait.Milliseconds()})
	if err != nil {
		return Answer{}, err
	}
	return Answer{Signed: signed}, nil
}

func (s Signer) signAnswer(claims answerClaims) (string, error) {
	if claims.Challenge == "" {
		return "", errors.New("access list: a question has no challenge")
	}
	return s.sign(answerType, claims)
}

// Outcome says what an answer means to the follower that asked.
type Outcome string

const (
	// Current is the number and the hash that the follower has stored.
	Current Outcome = "current"
	// Renumbered is a higher number for the list that the follower has stored.
	Renumbered Outcome = "renumbered"
	// NewList is a higher number with another list, which the answer brings.
	NewList Outcome = "new_list"
	// ListMissing is a higher number with another list, which the answer does not bring, since
	// another copy of the follower has replaced the list that the question named. The follower asks
	// again.
	ListMissing Outcome = "list_missing"
	// Late is an answer that another one has overtaken: its number is below the stored one, and not
	// below that of the question.
	Late Outcome = "late"
	// Contradicts is a number below that of the question, or the number of the question or of the
	// stored record with another hash. Dispatch gives no such answer, so an operator has to look.
	Contradicts Outcome = "contradicts"
	// Unknown is Dispatch's word that it cannot know which list is the newest. The follower goes on
	// by the one that it has.
	Unknown Outcome = "unknown"
)

// RenewsContact reports whether the answer shows that the follower is up to date once it has
// stored the verdict. No other answer, and no refused one, moves the time of the last contact.
func (o Outcome) RenewsContact() bool {
	return o == Current || o == Renumbered || o == NewList
}

// Alerts reports whether an operator has to learn of the answer.
func (o Outcome) Alerts() bool { return o == Contradicts }

// Verdict is what Judge makes of an answer. Record is the answer's, zero for Unknown; a follower
// stores it where the outcome renews contact. List and Body are the new list and its bytes, for
// NewList alone. Wait is how long to wait until the next question, from 0 to MaxWait, and moves no
// deadline.
type Verdict struct {
	Outcome Outcome
	Record  Record
	List    List
	Body    []byte
	Wait    time.Duration
}

// Judge decides what answer means to the follower that asked question and has stored now. stored
// can be newer than the question's record, since another copy of the follower can have written it
// in the meantime.
//
// An error is a refusal, of which nothing is applied and which renews no contact: ErrSignature
// where no configured key has signed the answer or its record, ErrOtherQuestion where it is to
// another question, and ErrList where its list is not the one whose hash is signed or cannot be
// read.
//
// Judge reads and writes nothing outside its arguments and knows no clock, and MaxListBytes and
// MaxPackedListBytes bound what it unpacks, so a follower can call it while it holds the lock of
// its stored record. The follower counts its contact from the moment at which it sent the question.
func (k Keys) Judge(question Question, answer Answer, stored Record) (Verdict, error) {
	payload, err := k.verify(answer.Signed, answerType)
	if err != nil {
		return Verdict{}, err
	}
	var claims answerClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return Verdict{}, fmt.Errorf("%w: %v", ErrSignature, err)
	}
	if claims.Challenge != question.Challenge {
		return Verdict{}, ErrOtherQuestion
	}
	waitMS := min(max(claims.WaitMS, 0), MaxWait.Milliseconds())
	verdict := Verdict{Outcome: Unknown, Wait: time.Duration(waitMS) * time.Millisecond}
	if claims.Unknown {
		return verdict, nil
	}
	if err := k.VerifyRecord(claims.Record); err != nil {
		return Verdict{}, err
	}
	var list List
	var body []byte
	if len(answer.List) > 0 {
		if body, err = unpack(answer.List); err != nil {
			return Verdict{}, err
		}
		if list, err = Open(claims.Record, body); err != nil {
			return Verdict{}, err
		}
	}
	verdict.Record = claims.Record
	verdict.Outcome = outcomeOf(question.Record, stored, claims.Record, body != nil)
	if verdict.Outcome == NewList {
		verdict.List, verdict.Body = list, body
	}
	return verdict, nil
}

func outcomeOf(asked, stored, answered Record, listed bool) Outcome {
	switch {
	case answered.number < asked.number,
		answered.number == asked.number && answered.hash != asked.hash,
		answered.number == stored.number && answered.hash != stored.hash:
		return Contradicts
	case answered.number < stored.number:
		return Late
	case answered.number == stored.number:
		return Current
	case answered.hash == stored.hash:
		return Renumbered
	case listed:
		return NewList
	default:
		return ListMissing
	}
}
