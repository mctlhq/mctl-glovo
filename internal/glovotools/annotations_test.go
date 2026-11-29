package glovotools

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"testing"

	"github.com/mark3labs/mcp-go/server"
)

// listedHints returns name -> readOnlyHint, destructiveHint from tools/list.
func listedHints(t *testing.T, b *Backend) (read, write []string) {
	t.Helper()
	srv := server.NewMCPServer("test", "0")
	b.Install(srv)
	resp := srv.HandleMessage(context.Background(), json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Annotations struct {
					ReadOnly    *bool `json:"readOnlyHint"`
					Destructive *bool `json:"destructiveHint"`
				} `json:"annotations"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, tl := range got.Result.Tools {
		a := tl.Annotations
		if a.ReadOnly == nil || a.Destructive == nil || *a.ReadOnly == *a.Destructive {
			t.Fatalf("%s: missing or contradicting hints", tl.Name)
		}
		if *a.ReadOnly {
			read = append(read, tl.Name)
		} else {
			write = append(write, tl.Name)
		}
	}
	sort.Strings(read)
	sort.Strings(write)
	return read, write
}

func TestHostedToolsAnnounceWhatTheyChange(t *testing.T) {
	var reads []string
	for n := range hostedReadTools {
		reads = append(reads, n)
	}
	sort.Strings(reads)
	location := []string{"glovo_select_location", "glovo_set_location"}
	withBasket := []string{"glovo_add_to_basket", "glovo_remove_from_basket", "glovo_select_location", "glovo_set_location", "glovo_set_quantity"}

	for name, tc := range map[string]struct {
		writes bool
		want   []string
	}{
		"read-only deployment": {false, location},
		"basket writes on":     {true, withBasket},
	} {
		t.Run(name, func(t *testing.T) {
			read, write := listedHints(t, newHostedEnvWith(t, tc.writes).b)
			if !reflect.DeepEqual(read, reads) {
				t.Errorf("read-only tools = %v, want %v", read, reads)
			}
			if !reflect.DeepEqual(write, tc.want) {
				t.Errorf("writing tools = %v, want %v", write, tc.want)
			}
		})
	}
}
