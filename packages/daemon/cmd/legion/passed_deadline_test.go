package main

import "github.com/sjawhar/legion/daemon/internal/testwait"

type passedDeadline struct{ *testwait.PassedDeadline }

func newPassedDeadline() passedDeadline { return passedDeadline{testwait.NewPassedDeadline()} }

func (d passedDeadline) pass() { d.Pass() }
