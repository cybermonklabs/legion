package mailrules

// RefusalWrites names the reservation and the confirmed writes made under its notice identity.
type RefusalWrites struct {
	Reservation      RefusalReservation
	DeadLetterNotice string
	SenderNotice     string
}

// FinishRefusal acknowledges only after both writes stand under the reserved identity.
func FinishRefusal(f RefusalWrites) string {
	if f.Reservation.Notice == "" || f.DeadLetterNotice != f.Reservation.Notice || f.SenderNotice != f.Reservation.Notice {
		return "later"
	}
	return "refused"
}
