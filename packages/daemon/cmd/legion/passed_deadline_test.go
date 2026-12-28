package main

import "github.com/cybermonklabs/legion/packages/daemon/internal/testwait"

type passedDeadline struct{ *testwait.PassedDeadline }

func newPassedDeadline() passedDeadline { return passedDeadline{testwait.NewPassedDeadline()} }

func (d passedDeadline) pass() { d.Pass() }
