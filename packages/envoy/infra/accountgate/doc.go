// Package accountgate keeps a deploy of a clustered hub from going on before every server is shown to
// run the accounts of the hub's file.
//
// Its parts run in three places. Withdraw is what the hub component calls before it writes the
// StatefulSet. Gate is what the deploy asks after that: it starts a Job where a comparison is due, and
// writes the proof only with the digest that the Job gave back. Command is what the Job runs: it alone
// reads the servers, on their monitoring port, and it signs in nowhere.
//
// What cannot be read counts as a no. An error or a line of this package names servers, accounts, kinds
// of difference and Kubernetes objects, and no client, subject or address.
package accountgate
