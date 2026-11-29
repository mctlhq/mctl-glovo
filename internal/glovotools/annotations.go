package glovotools

import "github.com/mark3labs/mcp-go/mcp"

// MCP annotations of a hosted backend. Clients use them to tell a tool that
// only reads from one that changes something; without them a client may show
// every tool as one that writes or deletes.
//
// The read list is explicit: a tool that is not in it is announced as one
// that writes, so a new tool is never called read-only by omission. A
// session-file backend (glovo-home) stays exactly as upstream, without
// annotations.
//
// "Reads" means that the call changes neither the Glovo account nor what the
// person stored here. A token refresh, which any call may need, is not such a
// change.

// hostedReadTools only read.
var hostedReadTools = map[string]bool{
	"glovo_analyze_order_history":     true,
	"glovo_auth_status":               true,
	"glovo_browse_store_catalog":      true,
	"glovo_browse_stores":             true,
	"glovo_get_basket":                true,
	"glovo_get_location":              true,
	"glovo_get_order_items":           true,
	"glovo_get_order_stats":           true,
	"glovo_get_product":               true,
	"glovo_get_purchase_history":      true,
	"glovo_get_saved_locations":       true,
	"glovo_get_shopping_guide":        true,
	"glovo_get_store":                 true,
	"glovo_get_store_menu":            true,
	"glovo_get_store_order_options":   true,
	"glovo_get_store_recommendations": true,
	"glovo_get_suggestions":           true,
	// Refuses in hosted mode, so it changes nothing.
	"glovo_login":              true,
	"glovo_plan_reorder":       true,
	"glovo_preview_reorder":    true,
	"glovo_search_locations":   true,
	"glovo_search_store_items": true,
}

// annotate returns the annotations of a hosted tool. The writing tools (the
// delivery location and the basket) replace or remove what was there, so they
// are also announced as destructive.
func annotate(name string) mcp.ToolAnnotation {
	read := hostedReadTools[name]
	return mcp.ToolAnnotation{
		ReadOnlyHint:    mcp.ToBoolPtr(read),
		DestructiveHint: mcp.ToBoolPtr(!read),
	}
}
