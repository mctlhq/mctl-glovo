package linkflow

import (
	"html/template"
	"time"
)

// The pages carry no script and no style attribute. Their one inline <style>
// (pageCSS) is admitted by its sha256 in the CSP (pageCSP), the same way the
// landing page does it; everything else stays denied.
var pageTmpl = template.Must(template.New("link").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Link a Glovo account</title>
<style>` + pageCSS + `</style>
</head>
<body>
<header class="band"><div class="wrap">
<h1>Link your Glovo account</h1>
<p>Consent text version <code>{{.Version}}</code>.</p>
</div></header>
<main class="wrap">
<section>
<ul>
{{range .Text}}<li>{{.}}</li>
{{end}}</ul>
</section>
<section>
{{if .Code}}
<h2>Your one-time link code</h2>
<p>This code is shown once. It expires at {{.Expires}} and only the newest code works.</p>
<p><code class="code">{{.Code}}</code></p>
<p>Normally you do not need this page: <code>glovo-link</code> requests its own code after one MCTL login. Never pass a code as a command-line argument.</p>
<p>The helper shows the MCTL account the code belongs to. If it is not yours, answer no.</p>
{{else}}
<h2>How linking works</h2>
<p>Linking is one command, <code>glovo-link</code>, run on your own computer (macOS or Linux). It needs Go and Google Chrome. Your Glovo account must be able to sign in with a password or an email code. Accounts that only use Google or Facebook sign-in cannot be linked yet.</p>
<ol>
<li>Open <code>{{.AccessURL}}</code>, sign in with the Google account you connect your assistant with, record your consent to this text and request access. Wait until the request is approved before you continue.</li>
<li>Install the helper: <code>go install github.com/mctlhq/mctl-glovo/cmd/glovo-link&#64;{{.HelperVersion}}</code></li>
<li>Run <code>glovo-link -client-id {{.ClientID}}</code>. If your shell does not find the command, it is in the <code>bin</code> folder of <code>go env GOPATH</code>.</li>
<li>A Chrome window with an empty, temporary profile opens on Glovo's login page. Sign in there within 5 minutes with your password or an email code, not with the Google button: Google may refuse to sign in inside that window. The window closes by itself, and its profile is deleted.</li>
<li>Sign in to MCTL once in your browser when the helper asks. It requests a one-time code for your account, shows which MCTL account it belongs to and asks you to confirm. There is nothing to paste.</li>
</ol>
<p>The helper keeps your Glovo session in memory, never writes it to a file or shows it, and sends it only to this service after you confirm.</p>
<p>To remove your stored session later, run <code>glovo-link -unlink -client-id {{.ClientID}}</code>.</p>
{{end}}
</section>
</main>
</body>
</html>
`))

type pageData struct {
	Version       string
	Text          []string
	Code          string
	Expires       string
	HelperVersion string
	ClientID      string
	AccessURL     string
}

func newPage(code string, expires time.Time) pageData {
	d := pageData{Version: ConsentVersion, Text: ConsentText, Code: code,
		HelperVersion: HelperVersion, ClientID: HelperClientID, AccessURL: AccessURL}
	if code != "" {
		d.Expires = expires.UTC().Format(time.RFC3339)
	}
	return d
}
