package tokenstore

import (
	"encoding/json"

	"github.com/mctlhq/mctl-glovo/internal/glovoapi"
)

// sessionFields and locationFields are everything a stored session may hold.
// The consent text (linkflow.ConsentText) names it to the person, so a field
// added here is a change of that text and of its version.
var (
	sessionFields = []string{
		"accessToken", "refreshToken", "expiresIn", "tokenType", "scope", "createdAt", "updatedAt",
		"customerId", "deviceUrn", "perseusClientId", "perseusSessionId", "perseusSessionTimestamp",
	}
	locationFields = []string{
		"latitude", "longitude", "accuracy", "countryCode", "cityCode", "languageCode",
		"appVersion", "clientInfo", "perseusConsent",
		"deviceUrn", "perseusClientId", "perseusSessionId", "perseusSessionTimestamp",
	}
)

// storedSession returns the part of sess that is stored: the listed fields,
// and of the location only the listed ones. A session file carries more (the
// customer's name and e-mail address among it), and an upload is whatever the
// caller sends, so every other field is dropped before encryption. Only plain
// values pass: an object or a list under a listed name would carry anything.
// The customer id of the file's customer object moves to customerId. sess is
// not modified.
func storedSession(sess glovoapi.Session) glovoapi.Session {
	out := glovoapi.Session(plainFields(sess, sessionFields))
	if out.CustomerID() == "" {
		if c, ok := sess["customer"].(map[string]any); ok {
			if id, present := c["id"]; present && plain(id) {
				out["customerId"] = id
			}
		}
	}
	if loc, ok := sess["location"].(map[string]any); ok {
		out["location"] = plainFields(loc, locationFields)
	}
	return out
}

func plainFields(m map[string]any, names []string) map[string]any {
	out := make(map[string]any, len(names)+1)
	for _, k := range names {
		if v, ok := m[k]; ok && plain(v) {
			out[k] = v
		}
	}
	return out
}

// plain reports whether v encodes as a JSON string, number, boolean or null.
func plain(v any) bool {
	raw, err := json.Marshal(v)
	return err == nil && len(raw) > 0 && raw[0] != '{' && raw[0] != '['
}
