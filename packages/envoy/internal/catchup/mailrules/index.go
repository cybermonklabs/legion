package mailrules

import "slices"

// MailboxIndex is a hint of the newest copies, never proof of their chain.
type MailboxIndex struct {
	Numbers []uint64
	Before  uint64
	Newest  uint64
}

// MissingNumbers describes the index's hint and whether its beginning reaches the requested place.
type MissingNumbers struct {
	Numbers  []uint64
	Complete bool
}

// MissingAfter is the one interpretation of the row's numbers above a mailbox place.
func MissingAfter(index MailboxIndex, after uint64) MissingNumbers {
	if after >= index.Newest {
		return MissingNumbers{Complete: true}
	}
	if len(index.Numbers) == 0 || index.Numbers[len(index.Numbers)-1] != index.Newest {
		return MissingNumbers{}
	}
	previous := index.Before
	for _, n := range index.Numbers {
		if n <= previous {
			return MissingNumbers{}
		}
		previous = n
	}
	i := 0
	for i < len(index.Numbers) && index.Numbers[i] <= after {
		i++
	}
	return MissingNumbers{Numbers: slices.Clone(index.Numbers[i:]), Complete: after >= index.Before}
}
