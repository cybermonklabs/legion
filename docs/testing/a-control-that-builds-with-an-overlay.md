# A control that builds with an overlay

`go test -overlay` runs a test against a changed copy of a source file, without an edit in the checkout.

- **Make the copy again after each merge.**
  An overlay replaces the whole file, so a copy from before a merge takes the merged change out of that file again.
  The control then fails for another reason than the rule that it removes.

- **Change the copy with a script.**
  Read the checkout's current file, and replace one text that must occur exactly once.
  The script stops when the text has changed, and the control does not run on a file that it did not change.
