package tokenstore

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/mctlhq/mctl-glovo/internal/glovoapi"
)

// decoded is a session as it reads back from its plaintext.
func decoded(t *testing.T, raw string) glovoapi.Session {
	t.Helper()
	s, err := decodeSession([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// skillSession is shaped like a glovo-skill session file: everything the
// store keeps, and fields it must not keep, marked ZQXJ.
const skillSession = `{
 "accessToken":"access-F","refreshToken":"refresh-F","expiresIn":3600,"tokenType":"Bearer","scope":null,
 "createdAt":1700000000000,"updatedAt":"2026-01-01T00:00:00.000Z","deviceUrn":"urn:device:F",
 "perseusClientId":"pc","perseusSessionId":"ps","perseusSessionTimestamp":1700000000001,
 "customer":{"id":4242,"name":"ZQXJ Name","email":"zqxj@example.test"},
 "name":"ZQXJ Name","email":"zqxj@example.test","phoneNumber":"ZQXJ","exp":1700003600,
 "location":{"latitude":"41.5","longitude":2.5,"accuracy":"10","countryCode":"XX","cityCode":"TST","languageCode":"en",
  "appVersion":"v1","clientInfo":"web","perseusConsent":"essential","deviceUrn":"urn:loc","perseusClientId":"lpc",
  "perseusSessionId":"lps","perseusSessionTimestamp":"7","title":"ZQXJ Street 1","address":{"street":"ZQXJ"},"contact":"ZQXJ"}
}`

const skillStored = `{
 "accessToken":"access-F","refreshToken":"refresh-F","expiresIn":3600,"tokenType":"Bearer","scope":null,
 "createdAt":1700000000000,"updatedAt":"2026-01-01T00:00:00.000Z","deviceUrn":"urn:device:F",
 "perseusClientId":"pc","perseusSessionId":"ps","perseusSessionTimestamp":1700000000001,
 "customerId":4242,
 "location":{"latitude":"41.5","longitude":2.5,"accuracy":"10","countryCode":"XX","cityCode":"TST","languageCode":"en",
  "appVersion":"v1","clientInfo":"web","perseusConsent":"essential","deviceUrn":"urn:loc","perseusClientId":"lpc",
  "perseusSessionId":"lps","perseusSessionTimestamp":"7"}
}`

// The plaintext that is encrypted holds the listed fields and nothing else.
// The consent text names these fields: see fields.go before changing them.
func TestCheckSessionKeepsListedFieldsOnly(t *testing.T) {
	in := decoded(t, skillSession)
	raw, err := checkSession(in)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := decoded(t, string(raw)), decoded(t, skillStored); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored plaintext = %s", raw)
	}
	if !reflect.DeepEqual(in, decoded(t, skillSession)) {
		t.Fatal("the caller's session was modified")
	}
}

func TestStoredSessionCustomerIDAndNestedValues(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"top level wins":         {`{"customerId":"a","customer":{"id":"b"}}`, `{"customerId":"a"}`},
		"empty top level":        {`{"customerId":"","customer":{"id":"b"}}`, `{"customerId":"b"}`},
		"object as top level":    {`{"customerId":{"email":"ZQXJ"},"customer":{"id":"b"}}`, `{"customerId":"b"}`},
		"object as customer id":  {`{"customer":{"id":{"email":"ZQXJ"}}}`, `{}`},
		"list as customer id":    {`{"customer":{"id":["ZQXJ"]}}`, `{}`},
		"customer without an id": {`{"customer":{"name":"ZQXJ"}}`, `{}`},
		"customer is a string":   {`{"customer":"ZQXJ"}`, `{}`},
		"object under a listed":  {`{"scope":{"email":"ZQXJ"},"tokenType":["ZQXJ"]}`, `{}`},
		"nested in location":     {`{"location":{"cityCode":{"email":"ZQXJ"},"latitude":["ZQXJ"]}}`, `{"location":{}}`},
		"location is a string":   {`{"location":"ZQXJ Street"}`, `{}`},
	} {
		if got, want := storedSession(decoded(t, tc.in)), decoded(t, tc.want); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: stored = %v, want %v", name, got, want)
		}
	}
}

// What a link stores, and what Glovo is asked about before it, is the listed
// fields only; a row written before that loses the rest at its next write.
func TestUnlistedFieldsAreNeverStored(t *testing.T) {
	forEachDB(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		var validated glovoapi.Session
		h.st.validateLink = func(_ context.Context, s glovoapi.Session) error {
			validated = s
			return nil
		}
		check := func(what string, s glovoapi.Session) {
			t.Helper()
			raw, err := json.Marshal(map[string]any(s))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(strings.ToLower(string(raw)), "zqxj") || s["customer"] != nil || s.CustomerID() != "4242" {
				t.Fatalf("%s = %s", what, raw)
			}
		}
		h.link(pidA, decoded(t, skillSession))
		check("validated session", validated)
		check("stored session", h.stored(pidA))

		// An earlier release stored the upload as it came.
		old := h.row(pidA)
		ct, err := h.transit.client(t).Encrypt(ctx, keyContext(h.pid(pidA), old.LinkID), []byte(skillSession))
		if err != nil {
			t.Fatal(err)
		}
		kv, err := keyVersionOf(ct)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.raw.UpsertLink(ctx, LinkWrite{PID: pidA, LinkID: old.LinkID, ConsentVersion: "consent-v1", Ciphertext: ct, KeyVersion: kv, WriteID: newID("glw_")}); err != nil {
			t.Fatal(err)
		}
		if h.stored(pidA)["email"] == nil {
			t.Fatal("the earlier row was not set up: the check below would pass vacuously")
		}
		if err := setCity(leaseClient(t, h, pidA), "NEW"); err != nil {
			t.Fatal(err)
		}
		got := h.stored(pidA)
		if storedCity(got) != "NEW" {
			t.Fatalf("location not stored: %v", got["location"])
		}
		check("session after the next write", got)
	})
}
