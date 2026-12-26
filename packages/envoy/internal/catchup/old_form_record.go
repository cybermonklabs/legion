package catchup

import "github.com/sjawhar/envoy/listenerwire"

func heldOldFormRecord(chain listenerwire.RecoveryChain) (listenerwire.RecoveryLink, bool) {
	links := chain.Links()
	var newestCut uint64
	for _, link := range links {
		if link.ChainCut {
			newestCut = max(newestCut, link.Epoch)
		}
	}
	var held listenerwire.RecoveryLink
	for _, link := range links {
		if link.Epoch > newestCut && link.Epoch > held.Epoch && (link.StartedAt.IsZero() || link.ReplacedStreamID == "") {
			held = link
		}
	}
	return held, held.Epoch != 0
}
