package workspace

import (
	"fmt"
	"os"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

const ReviewHeadEnv = "LEGION_REVIEW_HEAD"

// ReviewOrigin holds the forge URL and the read credential used to fill missing review objects.
type ReviewOrigin struct {
	URL        string
	credential func() (remote, error)
}

func (o ReviewOrigin) IsZero() bool { return o.credential == nil }

// OriginWithToken obtains a read lease only when a fetch needs it.
func OriginWithToken(url string, token func() (string, error), credentialDir string) ReviewOrigin {
	return ReviewOrigin{URL: url, credential: func() (remote, error) {
		value, err := token()
		if err != nil {
			return remote{}, err
		}
		return newProvisioningCredential(credentialDir, value)
	}}
}

// OriginWithHelper uses the role's GitHub credential without reading workspace configuration.
func OriginWithHelper(url string) ReviewOrigin {
	return ReviewOrigin{URL: url, credential: func() (remote, error) {
		return remote{env: []string{
			"GIT_ASKPASS=",
			"GIT_TERMINAL_PROMPT=0",
			"GIT_CONFIG_COUNT=4",
			"GIT_CONFIG_KEY_0=credential.helper",
			"GIT_CONFIG_VALUE_0=",
			"GIT_CONFIG_KEY_1=credential.https://github.com.helper",
			"GIT_CONFIG_VALUE_1=" + GitHubCredentialHelper,
			"GIT_CONFIG_KEY_2=credential.useHttpPath",
			"GIT_CONFIG_VALUE_2=true",
			"GIT_CONFIG_KEY_3=credential.interactive",
			"GIT_CONFIG_VALUE_3=false",
		}}, nil
	}}
}

// ReviewRootOf locates the retired clone root so other roles cannot read it.
func ReviewRootOf(dir string) (string, error) {
	if _, err := locationOf(dir); err != nil {
		return "", err
	}
	return ReviewRoot(stateDirOf(dir)), nil
}

// RemoveReviewClone removes a retired clone when its issue workspace is removed.
// Moving it aside first lets the next removal finish an interrupted delete.
func RemoveReviewClone(dir string) error {
	if err := refuseSymlinkedLayout(dir, dir); err != nil {
		return err
	}
	aside := removingPath(dir)
	if err := rolefile.RemoveTree(aside); err != nil {
		return fmt.Errorf("clear a stale removal of review clone %s: %w", dir, err)
	}
	if exists, err := pathExists(dir); err != nil {
		return err
	} else if exists {
		if err := os.Rename(dir, aside); err != nil {
			return fmt.Errorf("rename review clone %s aside before removing it: %w", dir, err)
		}
	}
	return rolefile.RemoveTree(aside)
}
