package cipherfake

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/cipherwire"
)

type serviceEnd struct{ pod, account string }

// EndPod ends one pod of a service, named by its uid, as the broker's operator does.
func (b *Broker) EndPod(uid string) { b.end(serviceEnd{pod: uid}, time.Now()) }

// EndAccount ends each token that Google issued to the account at address by at.
func (b *Broker) EndAccount(address string, at time.Time) { b.end(serviceEnd{account: address}, at) }

func (b *Broker) end(ended serviceEnd, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.serviceEnds[ended] = at.UTC()
}

func (b *Broker) readServiceEnd(r *http.Request) (any, error) {
	query := r.URL.Query()
	asked := serviceEnd{pod: query.Get(cipherwire.ServiceEndPod), account: query.Get(cipherwire.ServiceEndAccount)}
	if (asked.pod == "") == (asked.account == "") {
		return nil, refuse(http.StatusBadRequest, "INVALID_REQUEST",
			fmt.Sprintf("the query names one pod by %s or one Google account by %s", cipherwire.ServiceEndPod, cipherwire.ServiceEndAccount))
	}
	at, ended := b.serviceEnds[asked]
	return cipherwire.ServiceEnd{Ended: ended, EndedAt: at}, nil
}
