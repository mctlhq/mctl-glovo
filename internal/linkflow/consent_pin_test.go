package linkflow

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// consentPins maps each ConsentVersion to the sha256 of its text. Changing a
// word of ConsentText without a new ConsentVersion (and a new line here) is a
// consent to a text the user was not shown, so it fails.
var consentPins = map[string]string{
	"c2-link-v2": "d03711fc253b87b764ff3a7aa9cd3d92f5da7f5ff95c2d48b536971ba932ef9a",
	"c2-link-v3": "db6f6546734541e6699fa661c29823087b1692fb2cb9f312c995a163fa3d0042",
}

func consentTextHash() string {
	sum := sha256.Sum256([]byte(strings.Join(ConsentText, "\n")))
	return hex.EncodeToString(sum[:])
}

func TestConsentTextIsPinnedToItsVersion(t *testing.T) {
	want, ok := consentPins[ConsentVersion]
	if !ok {
		t.Fatalf("ConsentVersion %q has no pinned text hash; add %q", ConsentVersion, consentTextHash())
	}
	if got := consentTextHash(); got != want {
		t.Fatalf("ConsentText changed under version %q (hash %s, pinned %s): bump ConsentVersion, mctl-api's version and this pin together", ConsentVersion, got, want)
	}
}
