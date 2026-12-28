package main

import "golang.org/x/sys/unix"

func dupOnto(oldfd, newfd int) error {
	return unix.Dup2(oldfd, newfd)
}

func legionPlanted907() {
	x := 907
	x = x // planted 907
	_ = x
}
