package nativeclient_test

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// lateKeeps checks the end of the host's wish, on a record of its own of what went out, came in and was told: lost ends an open
// wish only if another session keeps the role (it is live, has not handed it back and is not the program's last one), or if
// nobody can say who has it 5 seconds after a superseded. Else a claim follows, or the host hears pending.
type lateKeeps struct {
	open      bool
	word      int
	epoch     uint64
	over      map[uint64]bool
	who       string
	keeps     bool
	asked     int
	unsure    bool
	knew      map[int]uint64
	knewWho   map[int]string
	force     bool
	lastClaim int
	// isOut says that the last claim for the word has no answer and no named wait yet: until then no lost ends the wish.
	isOut bool
	// isBlind says that the last claim goes by force and names no epoch.
	isBlind bool
	// stays says that the refusal of the last claim was overtaken by a newer epoch of this session: then a read or a claim decides,
	// also where nobody can say who has the role.
	stays  bool
	lostAt time.Time
	why    string
}

// claims notes a word of the host to claim the role. Calls with a serial above word go out for it.
func (k *lateKeeps) claims(sent int, byForce bool) {
	k.open, k.word, k.force, k.isOut, k.stays, k.lostAt = true, sent, byForce, false, false, time.Time{}
}

func (k *lateKeeps) goes(c *lateCall) {
	if k.knew == nil {
		k.knew, k.knewWho, k.over = map[int]uint64{}, map[int]string{}, map[uint64]bool{}
	}
	k.knew[c.serial], k.knewWho[c.serial] = k.epoch, k.who
	if c.q.Verb == native.RoleCallVerbClaim {
		k.lastClaim, k.isOut, k.stays, k.lostAt = c.serial, true, false, time.Time{}
		k.isBlind = c.q.claim.Mode == native.RoleClaimModeHard && c.q.claim.IfEpoch == nil
	}
}

func (k *lateKeeps) names(who string, keeps bool, asked int) {
	k.who, k.keeps, k.asked, k.unsure = who, keeps, asked, false
}

// takes reads one answer.
func (k *lateKeeps) takes(c *lateCall) {
	var a struct {
		Result string `json:"result"`
		Reason string `json:"reason"`
		Holder *struct {
			Session    string `json:"session"`
			Process    string `json:"client_instance_id"`
			State      string `json:"holder_state"`
			HandedBack bool   `json:"handed_back"`
		} `json:"holder"`
		HolderEpoch uint64 `json:"holder_epoch"`
	}
	if json.Unmarshal(c.raw, &a) != nil {
		return
	}
	// A claim by force without an epoch does not go again by itself (K4): the read after it decides.
	k.isOut = k.isOut && c.serial != k.lastClaim && !(k.isBlind && c.q.Verb == native.RoleCallVerbRead && c.serial > k.lastClaim)
	defer func() {
		if !k.lostAt.IsZero() && !k.isOut && (k.keeps || k.who == "" && !k.stays) {
			k.open, k.lostAt = false, time.Time{}
		}
	}()
	if a.Result == "unavailable" {
		return
	}
	named := func() (string, bool) {
		switch h := a.Holder; {
		case h == nil:
			return nobodyKnown, false
		case h.Session == mySession && h.Process == myProcess && h.HandedBack:
			return nobodyKnown, false
		case h.Session == mySession && h.Process == myProcess:
			return mineKnown, false
		case h.Session == mySession:
			return twinKnown, false
		default:
			return h.Session, h.State == "live" && !h.HandedBack && h.Session != lastSession
		}
	}
	k.stays = k.stays || a.Result == "refused" && c.serial == k.lastClaim && k.who == mineKnown && k.knew[c.serial] < k.epoch
	switch who, keeps := named(); {
	case a.Result == "not_allowed":
		k.open, k.lostAt = false, time.Time{}
	case a.Result == "lease" && a.HolderEpoch < k.epoch:
		k.unsure = true
	case a.Result == "lease" && (a.HolderEpoch > k.epoch || k.who == "" || c.serial > k.asked):
		k.epoch = a.HolderEpoch
		if who == mineKnown && k.over[a.HolderEpoch] {
			k.unsure = true
			return
		}
		k.names(who, keeps, c.serial)
		if who == mineKnown && k.force && c.serial > k.word {
			k.open, k.lostAt = false, time.Time{}
		}
	case a.Result == "no_lease" && c.q.Verb == native.RoleCallVerbRead:
		if k.knew[c.serial] == k.epoch && c.serial > k.asked {
			k.over[k.epoch] = true
			k.names(nobodyKnown, false, c.serial)
		}
	case a.Result == "held" && a.HolderEpoch >= k.epoch && !k.over[a.HolderEpoch]:
		k.epoch = a.HolderEpoch
		k.names(mineKnown, false, max(k.asked, c.serial))
		if c.serial > k.word {
			k.open, k.lostAt = false, time.Time{}
		}
	case a.Result == "refused" && a.Reason == native.RoleClaimRefusalHeldByOther && c.serial == k.lastClaim && who != mineKnown && (c.serial > k.asked || k.knew[c.serial] == k.epoch && k.knewWho[c.serial] != who):
		isHard := c.q.claim.Mode == native.RoleClaimModeHard
		switch {
		case a.Holder == nil:
			who, keeps = unseenKnown, !isHard || c.q.claim.IfEpoch == nil
		case !isHard && who != twinKnown:
			keeps = !a.Holder.HandedBack
		}
		if k.who == mineKnown && k.knew[c.serial] == k.epoch {
			k.over[k.epoch] = true
		}
		k.names(who, keeps, max(k.asked, c.serial))
		k.unsure = who == lastSession
	case (a.Result == "superseded" || a.Result == "claim_again" || a.Result == "no_lease" || a.Result == "done" && c.q.Verb == native.RoleCallVerbRelease) && c.q.Epoch == k.epoch && !k.over[k.epoch]:
		k.over[k.epoch] = true
		if k.who == mineKnown || k.who == "" {
			next := nobodyKnown
			if a.Result == "superseded" {
				next = ""
			}
			k.names(next, false, k.asked)
		}
	}
}

// hears takes a word for the host. waits says that a claim has to wait for a time that the service named.
func (k *lateKeeps) hears(w nativeclient.WordKind, waits bool) {
	switch w {
	case nativeclient.WordNotAllowed:
		k.open, k.lostAt = false, time.Time{}
	case nativeclient.WordHeld, nativeclient.WordPending:
		k.lostAt = time.Time{}
	case nativeclient.WordLost:
		switch {
		case !k.open:
		case k.isOut || k.lastClaim <= k.word && !waits:
			k.lostAt, k.why = time.Now(), "its last claim still had no answer, and"
		case k.keeps || k.who == "" && !k.stays || k.unsure:
			k.open = false
		case k.who == "":
			k.lostAt, k.why = time.Now(), "the refusal of its last claim was overtaken, and"
		default:
			k.lostAt, k.why = time.Now(), "somebody who gives the role up or has gone had the role, and"
			if k.who == nobodyKnown || k.who == mineKnown {
				k.why = "nobody had the role, and"
			} else if k.who == twinKnown {
				k.why = "another process of the session had the role, and"
			}
		}
	}
}

// due says what is wrong once no claim and no pending has followed such a lost for longer than each pause of the rules.
func (k *lateKeeps) due(from time.Time) string {
	if k.lostAt.IsZero() || time.Since(latest(k.lostAt, from)) <= 76*time.Second {
		return ""
	}
	return "the host's open wish has ended with lost: by all that the library knew, " + k.why + " no claim follows"
}
