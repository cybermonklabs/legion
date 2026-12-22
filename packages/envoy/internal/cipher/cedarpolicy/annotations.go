package cedarpolicy

import (
	"fmt"
	"iter"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/sjawhar/envoy/internal/cipher/ghreqtype"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

type bounds struct {
	judge    uint32
	grant    time.Duration
	uncapped bool
}

type policyAnnotations struct {
	bounds
	permissions string
}

func CheckAnnotations(p Policy) error { _, err := annotations(p); return err }

func annotations(p Policy) (policyAnnotations, error) {
	var result policyAnnotations
	var judgeText, grantText string
	invalid := func(key, why string) (policyAnnotations, error) {
		return policyAnnotations{}, fmt.Errorf("policy %q: @%s %s", p.id, key, why)
	}
	for _, a := range p.tree().Annotations {
		value := string(a.Value)
		switch a.Key {
		case "note":
			if utf8.RuneCountInString(value) > 500 {
				return invalid("note", "must be at most 500 characters")
			}
		case "judgeSeconds":
			n, err := strconv.ParseUint(value, 10, 32)
			if err != nil || n == 0 || n > policy.MaxJudgeSeconds || strconv.FormatUint(n, 10) != value {
				return invalid("judgeSeconds", "must be whole seconds from 1 to 900")
			}
			result.judge = uint32(n)
			judgeText = value + "s"
		case "maxGrant":
			dur, err := policy.ParseMaxGrant(value)
			seconds, readErr := strconv.ParseInt(strings.TrimSuffix(value, "s"), 10, 64)
			if err != nil || readErr != nil || value != strconv.FormatInt(seconds, 10)+"s" {
				return invalid("maxGrant", "must be a positive duration in whole seconds")
			}
			result.grant = dur
			grantText = value
		case "githubPermissions":
			prev := ""
			for entry := range strings.SplitSeq(value, ",") {
				if entry <= prev || !ghreqtype.ValidPermission(entry) {
					return invalid("githubPermissions", "must list known permission:access entries in strictly increasing order")
				}
				prev = entry
			}
			result.permissions = value
		default:
			return invalid(string(a.Key), "is not a Cipher annotation")
		}
	}
	if p.tree().Effect != xast.EffectPermit {
		if judgeText != "" {
			return invalid("judgeSeconds", "is only allowed on a permit")
		}
		if grantText != "" {
			return invalid("maxGrant", "is only allowed on a permit")
		}
		if result.permissions != "" {
			return invalid("githubPermissions", "is only allowed on a permit")
		}
		return result, nil
	}
	judge := false
	for _, c := range p.tree().Conditions {
		if c.Condition != xast.ConditionWhen {
			continue
		}
		for n := range conjuncts(c.Body) {
			judge = judge || decisionCheck(n) == "judge"
		}
	}
	if judge != (judgeText != "") {
		return invalid("judgeSeconds", "must appear exactly on permits with a top-level judge decision test")
	}
	foundJudge, foundGrant := false, false
	for _, c := range p.tree().Conditions {
		if c.Condition != xast.ConditionWhen {
			continue
		}
		for cap := range caps(c.Body) {
			if cap.noSession {
				if cap.text != grantText {
					return invalid("maxGrant", "must match the non-session lifetime cap")
				}
				foundGrant = true
				continue
			}
			if !judge {
				return invalid("maxGrant", "requires a lifetime cap that excludes session grants")
			}
			if foundJudge || cap.text != judgeText {
				return invalid("judgeSeconds", "requires exactly one bare lifetime cap matching the annotation")
			}
			foundJudge = true
		}
	}
	if judge && !foundJudge {
		return invalid("judgeSeconds", "requires a bare top-level lifetime cap")
	}
	if grantText != "" && !foundGrant {
		return invalid("maxGrant", "requires a top-level lifetime cap that excludes session grants")
	}
	return result, nil
}

func conjuncts(n xast.IsNode) iter.Seq[xast.IsNode] {
	return func(yield func(xast.IsNode) bool) { walkConjuncts(n, yield) }
}

func walkConjuncts(n xast.IsNode, yield func(xast.IsNode) bool) bool {
	if a, ok := n.(xast.NodeTypeAnd); ok {
		return walkConjuncts(a.Left, yield) && walkConjuncts(a.Right, yield)
	}
	return yield(n)
}

type capCheck struct {
	text      string
	noSession bool
}

func caps(n xast.IsNode) iter.Seq[capCheck] {
	return func(yield func(capCheck) bool) { walkCaps(n, yield) }
}

func walkCaps(n xast.IsNode, yield func(capCheck) bool) bool {
	if a, ok := n.(xast.NodeTypeAnd); ok {
		if noSession(a.Left) {
			if text := lifetimeCap(a.Right); text != "" {
				return yield(capCheck{text: text, noSession: true})
			}
		}
		if noSession(a.Right) {
			if text := lifetimeCap(a.Left); text != "" {
				return yield(capCheck{text: text, noSession: true})
			}
		}
		return walkCaps(a.Left, yield) && walkCaps(a.Right, yield)
	}
	if text := lifetimeCap(n); text != "" {
		return yield(capCheck{text: text})
	}
	return true
}

func noSession(n xast.IsNode) bool {
	negated, ok := n.(xast.NodeTypeNot)
	return ok && attribute(negated.Arg, "context", "session")
}

func lifetimeCap(n xast.IsNode) string {
	le, ok := n.(xast.NodeTypeLessThanOrEqual)
	if !ok || !attribute(le.Left, "context", "lifetime") {
		return ""
	}
	fn, ok := le.Right.(xast.NodeTypeExtensionCall)
	if !ok || fn.Name != "duration" || len(fn.Args) != 1 {
		return ""
	}
	value, _ := literal[types.String](fn.Args[0])
	return string(value)
}
