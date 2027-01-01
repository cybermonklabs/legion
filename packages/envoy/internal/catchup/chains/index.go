package chains

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Index is what fan-out's row still says of this mailbox. The numbers of a row count under the identity that it names:
// of one from before a recovery those up to the end that stayed right, and where nobody knows that end, those up to the
// store's last number. If none of the listed ones counts, Newest is the number that the oldest of them names, or that end
// itself where the oldest names a higher one. A row without Steps does not say what stands below its newest number, so
// it proves no beginning.
func Index(row native.FanoutRow, mailbox stores.Identity) mailrules.MailboxIndex {
	if row.Copy == 0 {
		return mailrules.MailboxIndex{}
	}
	numbers := append([]uint64{row.Copy}, row.Steps...)
	slices.Reverse(numbers)
	before, numbers := numbers[0], numbers[1:]
	if len(row.Steps) == 0 {
		before, numbers = row.Copy-1, []uint64{row.Copy}
	}
	if row.MailboxID != mailbox.Name {
		end := mailbox.Info.State.LastSeq
		if name, through, known := mailbox.Previous(); known && name == row.MailboxID {
			end = through
		}
		numbers = slices.DeleteFunc(numbers, func(number uint64) bool { return number > end })
		if len(numbers) == 0 {
			return mailrules.MailboxIndex{Newest: min(before, end)}
		}
	}
	return mailrules.MailboxIndex{Numbers: numbers, Before: before, Newest: numbers[len(numbers)-1]}
}
