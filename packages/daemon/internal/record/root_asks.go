package record

type RootAsk struct {
	Issue           string
	Ask             string
	Kind            string
	Artifact        string
	Open            bool
	Seq             int64
	WaitingOn       string
	WaitingOnSeq    int64
	ClosedBy        string
	ClosedSeq       int64
	ByTree          bool
	PersonSeq       int64
	PersonAnswerSeq int64
	Decline         *AskDecline
}

type AskDecline struct {
	Note  string
	Words string
}

const (
	AskQuestion = "question"
	AskApproval = "approval"
)

const (
	ClosedByPerson     = "person"
	ClosedByTree       = "tree"
	ClosedBySettlement = "settlement"
	ClosedByOther      = "other"
)

func (a RootAsk) WithHuman() bool { return a.Open && a.WaitingOn != "agent" }

func (a RootAsk) PersonActSeq() int64 {
	return max(a.PersonSeq, a.PersonAnswerSeq)
}

func (a RootAsk) Question() bool { return a.Kind == AskQuestion }
