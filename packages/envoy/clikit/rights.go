package clikit

// Right names a right that the caller's credential must hold to use a command, such as person.
type Right string

// NoRight declares that a command needs no right. The help always lists such a command.
const NoRight Right = "none"
