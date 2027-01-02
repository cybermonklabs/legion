package main

import "io"

const compareUsage = `usage: envoy-admin hub compare --cipher <file> --judge <file> [flags]
  --cipher <file>   Cipher's log: a JSON object in each line, as a pod writes
                    it, or the array of "gcloud logging read --format=json".
  --judge <file>    The log of envoy-login, in either form.
  --paths <paths>   The paths that the stack lets sessions in on, as
                    BROKER_NATS_PATHS_LET_IN has them: legacy,native (the
                    default) or legacy.
  --expect <file>   More names that have to sign in, a "<name> <user>" in each
                    line, such as a service that is started by hand.

It compares what the two programs decided about the same sign-ins at the NATS
hub, during the time that both logs cover, less 30 seconds at each end. It
calls no server.
Exit codes: 0 no difference, 1 a difference, 2 usage, a file that cannot be
read or no time in common, 3 no difference, but too little was compared.
`

func hubCommand([]string, io.Writer, io.Writer) int { return -1 }
