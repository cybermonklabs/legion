package mailrules_test

import "fmt"

type modelActionKind uint8

const (
	actionDuty modelActionKind = iota
	actionFanout
	actionCloseTopic
	actionLateCall
	actionMail
	actionLogLoss
	actionRecordLoss
	actionLogRestore
	actionBothRestore
	actionStart
	actionFollowNew
	actionEndU
	actionFollowU
	actionRightsGrow
	actionRightsTaken
	actionRightsReturn
	actionEndSession
	actionStop
	actionHeartbeat
	actionSign
	actionCall
	actionRow
	actionServiceList
	actionRenew
	actionReplace
	actionAnswer
	actionLostAnswer
	actionNote
	actionFull
	actionTakeover
	actionWrite
	actionExpire
	actionOutlived
	actionSendDelayed
	actionLateSend
)

type callResult uint8

const (
	callReconciles callResult = iota
	callChanged
	callNoList
	callEnded
	callUnavailable
	callUnexpected
	callBegins
)

func (r callResult) String() string {
	return [...]string{"first brings the list in order", "hears changed", "hears no_list", "hears ended", "hears unavailable", "hears an unexpected answer", "begins a writing"}[r]
}

type modelAction struct {
	kind    modelActionKind
	program int8
	number  int8
	other   int8
	call    callResult
	form    int8
	how     int8
}

func (a modelAction) String() string {
	program := a.program + 1
	switch a.kind {
	case actionDuty:
		return "the duty looks at the list"
	case actionFanout:
		return "fan-out reads"
	case actionCloseTopic:
		return "topic X is closed"
	case actionLateCall:
		return fmt.Sprintf("the late copy of program %d's call on %d comes and %s", program, a.number, a.call)
	case actionMail:
		return "other mail"
	case actionExpire:
		return "72 hours pass and older log entries expire"
	case actionOutlived:
		return "72 hours pass and each log entry of the session expires"
	case actionSendDelayed:
		return fmt.Sprintf("the writing on condition %d stays under way", a.number)
	case actionLateSend:
		return fmt.Sprintf("the late sending on condition %d reaches the log", a.number)
	case actionLogLoss:
		return fmt.Sprintf("THE LOG LOSES %d", a.number)
	case actionRecordLoss:
		return fmt.Sprintf("THE RECORDS LOSE %d", a.number)
	case actionLogRestore:
		return fmt.Sprintf("AN OLDER LOG COMES BACK, up to %d", a.number)
	case actionBothRestore:
		return fmt.Sprintf("BOTH COME BACK OLDER, the log up to %d", a.number)
	case actionStart:
		return fmt.Sprintf("program %d starts with its number %d", program, a.number)
	case actionFollowNew:
		return fmt.Sprintf("program %d follows a new topic", program)
	case actionEndU:
		return fmt.Sprintf("program %d ends U", program)
	case actionFollowU:
		return fmt.Sprintf("program %d follows U", program)
	case actionRightsGrow:
		return fmt.Sprintf("program %d's rights grow", program)
	case actionRightsTaken:
		return "the project is taken away, both sign in again"
	case actionRightsReturn:
		return fmt.Sprintf("the project is taken away and given back, only program %d signs in between", program)
	case actionEndSession:
		return fmt.Sprintf("program %d's host ends the session", program)
	case actionStop:
		return fmt.Sprintf("program %d stops", program)
	case actionHeartbeat:
		return fmt.Sprintf("program %d sees another list in a heartbeat", program)
	case actionSign:
		return fmt.Sprintf("program %d signs in again before its call", program)
	case actionCall:
		form := [...]string{"", "start", "list", "whole list", "end"}[a.form]
		how := [...]string{"", ", and the answer is lost", ", and a second copy of it is still under way"}[a.how]
		return fmt.Sprintf("program %d's %s on %d %s%s", program, form, a.number, a.call, how)
	case actionRow:
		return "the row is used"
	case actionServiceList:
		return "the service writes the list without X"
	case actionRenew:
		return "a renewal is begun"
	case actionReplace:
		return "another session replaces this one"
	case actionAnswer:
		return "the log's answer is used"
	case actionLostAnswer:
		return "the log's answer is used, and the one to the program is lost"
	case actionNote:
		return "the gap is noted, and then the word for it"
	case actionFull:
		return "the log is full, the entry is taken out again"
	case actionTakeover:
		return "what stands there is taken over"
	case actionWrite:
		return fmt.Sprintf("the writing goes out on condition %d, and %d stands", a.number, a.other)
	default:
		panic("unknown model action")
	}
}
