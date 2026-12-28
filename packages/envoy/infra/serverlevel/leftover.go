package serverlevel

import (
	"errors"
	"fmt"
	"strings"
)

// Leftover is one message that one server alone still holds, as a clean stop can leave it.
type Leftover struct {
	Store  Store  `json:"store"`
	Number uint64 `json:"number"`
}

// Named is a leftover that the operator names, with what the servers answered about it.
type Named struct {
	Leftover
	// Holds says, for each of the hub's servers, whether its own copy holds the message. A server
	// that nobody could ask is not in it.
	Holds map[string]bool
	// Next is the holder's next number above this one, or 0 where it has none or nobody asked. With
	// 0, a holder whose first message is this one still leaves the others behind by their first
	// number, since it can hold a second message that nobody named.
	Next uint64
}

// Leftovers are the leftovers that Accept took. The zero value is none.
type Leftovers struct {
	holders map[Leftover]holder
}

type holder struct {
	server string
	next   uint64
}

// Accept takes the named leftovers for a comparison of servers. It refuses each one that not
// exactly one server holds: where two hold a message, the third has lost it. Its error names every
// one refused, and then none is taken.
func Accept(servers []string, named []Named) (Leftovers, error) {
	accepted := Leftovers{holders: make(map[Leftover]holder, len(named))}
	var refused []error
	for _, one := range named {
		server, err := one.holder(servers)
		if err != nil {
			refused = append(refused, fmt.Errorf("store %s, message %d: %w", one.Store, one.Number, err))
			continue
		}
		accepted.holders[one.Leftover] = holder{server: server, next: one.Next}
	}
	if len(refused) > 0 {
		return Leftovers{}, errors.Join(refused...)
	}
	return accepted, nil
}

func (n Named) holder(servers []string) (string, error) {
	var holders []string
	for _, server := range servers {
		holds, asked := n.Holds[server]
		if !asked {
			return "", fmt.Errorf("%s was not asked whether it holds it", server)
		}
		if holds {
			holders = append(holders, server)
		}
	}
	switch last := len(holders) - 1; {
	case last < 0:
		return "", errors.New("no server holds it")
	case last > 0:
		return "", fmt.Errorf("%s and %s hold it, and a leftover is on one server alone", strings.Join(holders[:last], ", "), holders[last])
	case n.Next != 0 && n.Next <= n.Number:
		return "", fmt.Errorf("the next number of its holder, %d, is not above it", n.Next)
	}
	return holders[0], nil
}

// without is server's copy c of store as it would be without the leftovers that it holds, so the
// plain measure over it answers as if they had never been there. Each lowers the count by one. The
// first number moves to the next one that is no leftover. Where nobody asked for that number, the
// first one stays the leftover's, which no other server holds, so the store cannot pass.
func (l Leftovers) without(store Store, server string, c Copy) Copy {
	leftovers := uint64(0)
	for leftover, holder := range l.holders {
		if leftover.Store == store && holder.server == server && c.First <= leftover.Number && leftover.Number <= c.Last {
			leftovers++
		}
	}
	if leftovers == 0 {
		return c
	}
	c.Messages = less(c.Messages, leftovers)
	if c.Messages == 0 {
		c.First = c.Last + 1
		return c
	}
	for {
		holder, ok := l.holders[Leftover{Store: store, Number: c.First}]
		if !ok || holder.server != server || holder.next == 0 {
			return c
		}
		c.First = holder.next
	}
}

func less(a, b uint64) uint64 { return a - min(a, b) }
