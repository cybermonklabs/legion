package bus

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// The waits of a start that waits out a refusal of its credential (WithCredentialWait): a second
// after the first refusal, each later one twice the one before, up to ten seconds. A refusal that
// lasts is a grant or a server configuration still on its way, as the hub's servers reload a new
// nkey only once the kubelet has refreshed their mounted configuration, about a minute after it
// changed. The doubling keeps a start that waits minutes from trying a server every second, and
// the cap keeps its next try within ten seconds of the reload that admits it.
const (
	credentialRetryFirst = time.Second
	credentialRetryCap   = 10 * time.Second
)

// credentialRefusal reports whether err, the error of a try of a start (startClient, and the start
// check WithStartCheck sets), is a refusal of the client's credential: the server refusing the
// connect (authorizationRefusal), or a request that the credential's grant does not cover
// (ErrPublishDenied, the server's permissions violation, recordPublishDenial). A start waits out
// the second kind at its start check alone: an owning client's ensure of the stream that the grant
// refuses got in past the connect, so the start ends at it at once and its caller tries again by
// its own rule (startRefusal, cmd/listener's connectListener).
func credentialRefusal(err error) bool {
	return authorizationRefusal(err) || errors.Is(err, ErrPublishDenied)
}

// endsStart is the error of a try of a start that no wait repairs, so the start ends at it at once:
// a start check's error that is no refusal of the credential (WithStartCheck), as a stream the
// server does not hold is to an edge listener, which may not create it. It reads as the error it
// carries.
type endsStart struct{ err error }

func (e endsStart) Error() string { return e.err.Error() }
func (e endsStart) Unwrap() error { return e.err }

// startClock is the clock a start that waits out refusals reads and waits on: a narrowing of
// clock.Clock, so clock.Real (the default, parseConnectOptions), a test's clocktest.Fake
// (WithStartClock) and this package's fakeStartClock each fit it.
type startClock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// startTryLateness is how late past its bound a start that waits out refusals of its credential
// may begin the try at the bound, the one the wait after a refusal, cut to end at the bound, leads
// to (waitOutCredentialRefusals). A sleep on the process's clock ends after its wait, never at it,
// by as long as the scheduler takes to run the start again, which on a loaded machine can be tens
// of milliseconds or more; without this, the try the bound schedules would never begin. Any other
// try after a refusal's wait, and the try at the bound past this, is not begun: the start ends
// instead. One second is the scheduling margin the listener's exit at its bound is held to beside
// a try's connectTimeout.
const startTryLateness = time.Second

// waitOutCredentialRefusals runs try, one try of a start, until it succeeds, and answers what it
// made. After a refusal of the credential (credentialRefusal) it waits credentialRetryFirst before
// the next try and doubles each wait up to credentialRetryCap, each wait cut to end at bound,
// counted from the first try; a try in progress at the bound may finish, its success counting, and
// no try begins after the bound on a refusal: it reads the clock as each such wait ends, before
// the try after it begins, and ends the start when the bound has passed. The one try a refusal's
// wait lets begin past the bound is the try at the bound, the one the wait cut to end at the bound
// leads to, which the clock may wake it for up to startTryLateness late.
//
// After any other error, a dial's that no wait for the credential repairs, it waits
// connectRetryWait, the wait after each failed dial of a start without the wait, the tenth too
// (connectTrying), and such errors count toward connectTries in a row whatever the bound, so no
// start ends on them sooner than one without the wait would: it ends where that start ends, a
// second after its tenth failed dial, and a connect begun with little of its bound left, as a later
// connect of the listener's start can be, still makes those ten tries. A refusal ends such a row.
// The start ends with the error of its last try at the first of the two limits, naming the last
// refusal (credentialWaitEnded, withLastRefusal), and at once on an error that no wait repairs
// (endsStart), with the error it carries, naming the last refusal too.
//
// refused, when not nil, is told of each refusal as it comes, with the wait before the next try is
// due, or zero when the start ends on it at once. A wait that ends past the bound ends the start
// after refused was told of its wait.
func waitOutCredentialRefusals(bound time.Duration, refused func(err error, next time.Duration), clock startClock, try func() (*Client, error)) (*Client, error) {
	end := clock.Now().Add(bound)
	retry := credentialRetryFirst
	var lastRefusal error
	others := 0
	for {
		client, err := try()
		if err == nil {
			return client, nil
		}
		var final endsStart
		if errors.As(err, &final) {
			return nil, withLastRefusal(final.err, lastRefusal)
		}
		if !credentialRefusal(err) {
			others++
			<-clock.After(connectRetryWait)
			if others == connectTries {
				return nil, withLastRefusal(err, lastRefusal)
			}
			continue
		}
		lastRefusal, others = err, 0
		next := retry
		retry = min(retry*2, credentialRetryCap)
		left := end.Sub(clock.Now())
		if left <= 0 {
			if refused != nil {
				refused(err, 0)
			}
			return nil, credentialWaitEnded(bound, err)
		}
		atBound := next >= left
		next = min(next, left)
		if refused != nil {
			refused(err, next)
		}
		<-clock.After(next)
		if late := clock.Now().Sub(end); late > 0 && (!atBound || late > startTryLateness) {
			return nil, credentialWaitEnded(bound, err)
		}
	}
}

// credentialWaitEnded is the error a start that waited out refusals of its credential ends with at
// its bound: refusal, the refusal its last try met. Only a refusal ends a start at its bound; a
// try that failed otherwise counts toward the ten tries in a row of a start without the wait
// (waitOutCredentialRefusals), whose last error the start ends with as it is (withLastRefusal), so
// no words of the credential wait reach a start that ended for another reason.
func credentialWaitEnded(bound time.Duration, refusal error) error {
	return fmt.Errorf("bus: the NATS server still refused the credential when the start's %s wait ran out: %w", bound, refusal)
}

// withLastRefusal is err, the error of the last of connectTries tries in a row that failed other
// than by a refusal, or of a try that ended the start at once (endsStart), naming refusal, the last
// refusal of the credential before it, when there was one. It wraps both, err first: errors.Is
// still finds the refusal (AuthorizationRefused), and a judge of the start's last try reads the
// chain of err alone (FinalTryChain, which follows only the first error of an error that wraps
// several), so cmd/listener's later connects try err again by the start rule rather than end on
// the refusal, and its main connect does not try again as a grant's refusal an error that a
// setting alone decides.
func withLastRefusal(err, refusal error) error {
	if refusal == nil {
		return err
	}
	return lastRefusalError{err: err, refusal: refusal}
}

// lastRefusalError is the error withLastRefusal makes: err, the error the start's last try ended
// with, and refusal, the last refusal of the credential before it, which the words after err name.
type lastRefusalError struct{ err, refusal error }

func (e lastRefusalError) Error() string {
	return e.err.Error() + " (last refusal of the credential: " + e.refusal.Error() + ")"
}

func (e lastRefusalError) Unwrap() []error { return []error{e.err, e.refusal} }

// LastTryError is err, the error a connect ended with, without the earlier refusal it names beside
// the error its last try failed with (withLastRefusal): that error alone, found along the
// connect's last try's chain (FinalTryChain). A start that waited out a refusal and then failed by
// another error is judged by that error, which says what the listener does next (cmd/listener's
// startStep.classify), and the refusal stays in the error the listener logs, for the operator who
// reads why the start waited. An error that names no earlier refusal is returned as it is.
func LastTryError(err error) error {
	for link := range FinalTryChain(err) {
		if named, ok := link.(lastRefusalError); ok {
			return named.err
		}
	}
	return err
}

// CredentialName names the NATS user the environment names its credential as (credential), for
// the line an operator reads to find the user a server refused: "nkey user" and the public key of
// a seed (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED), the variable that names a service's token, "no
// credential" when none is set, and the reason a credential is unusable. It never carries a seed
// or a token: nats.Nkey keeps the public key in the options it sets, which is all this reads of
// the seed's option.
func CredentialName(environment func(string) (string, bool)) string {
	option, err := credential(environment)
	switch {
	case err != nil:
		return "an unusable credential (" + err.Error() + ")"
	case option == nil:
		return "no credential"
	}
	if file, set := environment(ServiceTokenFileEnvVar); set {
		return "the service token " + ServiceTokenFileEnvVar + " names (" + file + ")"
	}
	if audience, set := environment(ServiceGoogleAudienceEnvVar); set {
		return "the Google identity token for the audience " + strings.TrimSpace(audience)
	}
	var options nats.Options
	if err := option(&options); err != nil || options.Nkey == "" {
		return "an nkey user whose public key could not be read"
	}
	return "nkey user " + options.Nkey
}
