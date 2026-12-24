package main

import (
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestSettingJudgmentsKeepIndependentRefusalsAndCloseCycles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		checks []struct {
			target  string
			reads   []string
			refuses bool
		}
		want map[string]judgmentState
	}{
		{"unset inputs are accepted", []struct {
			target  string
			reads   []string
			refuses bool
		}{{"a", []string{"home"}, true}}, map[string]judgmentState{"a": judgmentRefused, "home": judgmentAccepted}},
		{"cycle names both refusals", []struct {
			target  string
			reads   []string
			refuses bool
		}{{"a", []string{"b"}, true}, {"b", []string{"a"}, true}}, map[string]judgmentState{"a": judgmentRefused, "b": judgmentRefused}},
		{"own refusal survives a separate cross check", []struct {
			target  string
			reads   []string
			refuses bool
		}{{"a", nil, true}, {"a", []string{"b"}, false}, {"b", []string{"a"}, true}}, map[string]judgmentState{"a": judgmentRefused, "b": judgmentOpen}},
		{"external open propagates into a cycle", []struct {
			target  string
			reads   []string
			refuses bool
		}{{"cause", nil, true}, {"open", []string{"cause"}, false}, {"a", []string{"b", "open"}, true}, {"b", []string{"a"}, true}}, map[string]judgmentState{"cause": judgmentRefused, "open": judgmentOpen, "a": judgmentOpen, "b": judgmentOpen}},
		{"a cycle opens its clean member beside its refusing one", []struct {
			target  string
			reads   []string
			refuses bool
		}{{"a", []string{"b"}, true}, {"b", []string{"a"}, false}}, map[string]judgmentState{"a": judgmentRefused, "b": judgmentOpen}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := newSettingJudgments(func(string) (string, bool) { return "", false })
			for _, check := range tc.checks {
				set.check(check.target, "invalid", func(view *judgmentView) error {
					for _, name := range check.reads {
						view.get(name)
					}
					if check.refuses {
						return errors.New("refused")
					}
					return nil
				})
			}
			set.settle()
			for name, want := range tc.want {
				if got := set.state(name); got != want {
					t.Errorf("%s state = %v; want %v", name, got, want)
				}
			}
		})
	}
}

func TestSettingJudgmentsRequirementsDoNotReverseTheirTrigger(t *testing.T) {
	t.Parallel()
	set := newSettingJudgments(func(name string) (string, bool) { return "", false })
	set.check("trigger", "invalid", func(view *judgmentView) error {
		view.get("companion")
		return nil
	})
	set.require("companion", func(view *judgmentView) error {
		if view.accepted("trigger") {
			return errors.New("missing companion")
		}
		return nil
	})
	set.settle()
	if got := set.state("trigger"); got != judgmentOpen {
		t.Errorf("trigger state = %v; want open", got)
	}
	if got := set.state("companion"); got != judgmentRefused {
		t.Errorf("companion state = %v; want refused", got)
	}
}

func TestSettingJudgmentsRequirementCycleExportsARefusingReaderAsOpen(t *testing.T) {
	t.Parallel()
	set := newSettingJudgments(func(string) (string, bool) { return "", false })
	set.check("trigger", "invalid", func(*judgmentView) error { return nil })
	set.check("reader", "invalid", func(view *judgmentView) error {
		view.get("companion")
		return errors.New("refused")
	})
	set.require("companion", func(view *judgmentView) error {
		if view.accepted("reader") || view.accepted("trigger") {
			return errors.New("missing companion")
		}
		return nil
	})
	set.settle()
	for name, want := range map[string]judgmentState{"trigger": judgmentAccepted, "reader": judgmentOpen, "companion": judgmentRefused} {
		if got := set.state(name); got != want {
			t.Errorf("%s state = %v; want %v", name, got, want)
		}
	}
}

func TestSettingJudgmentsKeepAnIndependentRequirementTrigger(t *testing.T) {
	t.Parallel()
	set := newSettingJudgments(func(string) (string, bool) { return "set", true })
	set.check("cause", "invalid", func(*judgmentView) error { return errors.New("refused") })
	set.check("open", "invalid", func(view *judgmentView) error { view.get("cause"); return nil })
	for _, trigger := range []string{"open", "good"} {
		set.require("companion", func(view *judgmentView) error {
			if view.accepted(trigger) {
				return errors.New("missing companion")
			}
			return nil
		})
	}
	set.settle()
	var named []string
	for _, check := range set.checks {
		if check.state == judgmentRefused {
			named = append(named, check.name)
		}
	}
	if !reflect.DeepEqual(named, []string{"cause", "companion"}) {
		t.Errorf("named %v", named)
	}
}

func TestSettingJudgmentsRequirementsPropagateWithoutEnablingOutsideCycles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                             string
		cycle, ownRefusal, outsideRefusal, secondTrigger bool
		want                                             map[string]judgmentState
	}{
		{"acyclic requirements", false, false, false, false, map[string]judgmentState{"b": judgmentRefused, "c": judgmentOpen}},
		{"independent downstream trigger", false, false, false, true, map[string]judgmentState{"b": judgmentRefused, "c": judgmentOpen, "d": judgmentRefused}},
		{"cycle cannot trigger outside requirement", true, false, false, false, map[string]judgmentState{"b": judgmentRefused, "c": judgmentOpen}},
		{"own refusal vetoes cycle trigger", true, true, false, false, map[string]judgmentState{"b": judgmentAccepted, "c": judgmentRefused, "d": judgmentAccepted}},
		{"outside refusal vetoes cycle trigger", true, false, true, false, map[string]judgmentState{"r": judgmentRefused, "b": judgmentAccepted, "c": judgmentOpen, "d": judgmentAccepted}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := newSettingJudgments(func(string) (string, bool) { return "", false })
			set.check("c", "invalid", func(view *judgmentView) error { view.get("b"); return nil })
			if tc.ownRefusal {
				set.check("c", "invalid", func(*judgmentView) error { return errors.New("own refusal") })
			}
			if tc.outsideRefusal {
				set.check("r", "invalid", func(*judgmentView) error { return errors.New("outside refusal") })
				set.check("c", "invalid", func(view *judgmentView) error { view.get("r"); return nil })
			}
			set.require("b", func(view *judgmentView) error {
				trigger := "x"
				if tc.cycle {
					trigger = "c"
				}
				if view.accepted(trigger) {
					return errors.New("missing b")
				}
				return nil
			})
			set.require("d", func(view *judgmentView) error {
				if view.accepted("c") {
					return errors.New("missing d")
				}
				return nil
			})
			if tc.secondTrigger {
				set.require("d", func(view *judgmentView) error {
					if view.accepted("independent") {
						return errors.New("missing d")
					}
					return nil
				})
			}
			set.settle()
			for name, want := range tc.want {
				if got := set.state(name); got != want {
					t.Errorf("%s state = %v; want %v", name, got, want)
				}
			}
			if !tc.secondTrigger && set.state("d") == judgmentRefused {
				t.Error("a reader of required b enabled an outside requirement for d")
			}
		})
	}
}

func TestSettingJudgmentsOpenReaderSupportsNoCircularRequirement(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "forward", true: "reverse"}[reverse], func(t *testing.T) {
			set := newSettingJudgments(func(string) (string, bool) { return "", false })
			requirement := func(name, trigger string) func() {
				return func() {
					set.require(name, func(view *judgmentView) error {
						if view.accepted(trigger) {
							return errors.New("required")
						}
						return nil
					})
				}
			}
			registrations := []func(){
				func() { set.check("x", "invalid", func(*judgmentView) error { return nil }) },
				func() { set.check("a", "invalid", func(view *judgmentView) error { view.get("r"); return nil }) },
				func() { set.check("a", "invalid", func(view *judgmentView) error { view.get("b"); return nil }) },
				requirement("r", "x"),
				requirement("b", "a"),
			}
			if reverse {
				slices.Reverse(registrations)
			}
			for _, register := range registrations {
				register()
			}
			set.settle()
			var named []string
			for _, check := range set.checks {
				if check.state == judgmentRefused {
					named = append(named, check.name)
				}
			}
			if !slices.Equal(named, []string{"r"}) || set.state("a") != judgmentOpen {
				t.Errorf("named %v, a=%v; want only r required and a open", named, set.state("a"))
			}
		})
	}
}

func TestSettingJudgmentsKeepAllRequirementsOfAnInternalGroup(t *testing.T) {
	t.Parallel()
	for _, outside := range []bool{false, true} {
		t.Run(map[bool]string{false: "internal", true: "outside refused"}[outside], func(t *testing.T) {
			set := newSettingJudgments(func(string) (string, bool) { return "", false })
			set.check("domain", "conflict", func(view *judgmentView) error {
				view.get("issuer")
				if outside {
					view.get("cause")
				}
				return nil
			})
			if outside {
				set.check("cause", "invalid", func(*judgmentView) error { return errors.New("refused") })
			}
			for _, name := range []string{"issuer", "client", "secret", "external"} {
				set.require(name, func(view *judgmentView) error {
					if view.accepted("domain") {
						return errors.New("required")
					}
					return nil
				})
				if name != "external" {
					set.requirements[len(set.requirements)-1].group = 1
				}
			}
			set.settle()
			for _, name := range []string{"issuer", "client", "secret"} {
				want := judgmentRefused
				if outside {
					want = judgmentAccepted
				}
				if got := set.state(name); got != want {
					t.Errorf("%s = %v; want %v", name, got, want)
				}
			}
			if set.state("domain") != judgmentOpen || set.state("external") == judgmentRefused {
				t.Errorf("domain=%v external=%v; want open domain with no outside requirement", set.state("domain"), set.state("external"))
			}
		})
	}
}

func TestSettingJudgmentsResolveCrossGroupRequirementsInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "forward", true: "reverse"}[reverse], func(t *testing.T) {
			set := newSettingJudgments(func(string) (string, bool) { return "", false })
			set.check("trigger-a", "invalid", func(view *judgmentView) error { view.get("member-b"); return nil })
			set.check("trigger-b", "invalid", func(view *judgmentView) error { view.get("member-a"); return nil })
			names := []string{"a", "b"}
			if reverse {
				names[0], names[1] = names[1], names[0]
			}
			for group, name := range names {
				set.require("member-"+name, func(view *judgmentView) error {
					if view.accepted("trigger-" + name) {
						return errors.New("required")
					}
					return nil
				})
				set.requirements[len(set.requirements)-1].group = group + 1
			}
			set.settle()
			for _, name := range []string{"a", "b"} {
				if set.state("member-"+name) != judgmentRefused || set.state("trigger-"+name) != judgmentOpen {
					t.Errorf("%s: member=%v trigger=%v; want required and open", name, set.state("member-"+name), set.state("trigger-"+name))
				}
			}
		})
	}
}
