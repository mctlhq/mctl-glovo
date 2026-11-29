package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"html/template"
	"net/http"
	"net/url"
	"strings"
)

// The landing page at "/": what the server is, how to connect a client and
// what it will never do. Server-rendered in English, Spanish or Russian, no
// JavaScript, no external resources (the shared MCTL stylesheet is vendored
// into the page, see landing_css.go). The only inline style is admitted by
// its hash, so the page keeps a CSP as strict as the API routes.
//
// The text describes the hosted connector that the public host serves
// (cmd/mctl-glovo): the onboarding goes through the access page of mctl-api
// and the /link routes, and it is read-only for the basket. glovo-home
// renders the same template for its own "/", which the public host does not
// route to; its basket tools are not what this page describes.

const langCookie = "glovo_lang"

var landingLangs = []string{"en", "es", "ru"}

type landingText struct {
	Lang, Title, Lead, Preview                 string
	ConnectH, EndpointL, ClaudeAI, ClaudeCode  string
	ClaudeCodeThen, Other                      string
	StepsLead                                  string
	AccessH, Access, LinkH, Link, AddH, Add    string
	CanH                                       string
	Can                                        []string
	CanNote                                    string
	NeverH                                     string
	Never                                      []string
	SafeH                                      string
	Safe                                       []string
	Footer                                     string
	Locale, ProductName                        string
	SkipL, LangNavL, FooterNavL                string
	PrivacyL, ContactL                         string
	BtnConnect                                 string
	StatTools, StatNoPay, StatAuthL, StatAudit string
}

var landingTexts = map[string]landingText{
	"en": {
		Lang:           "en",
		Title:          "Glovo for your AI assistant",
		Lead:           "Connect Claude or any MCP client to your Glovo account: find stores and dishes, look through past orders, check your basket, get suggestions and plan a reorder. Each invited person links their own account. You fill the basket, place and pay for the order yourself, in the Glovo app.",
		Preview:        "Private preview: access is by invitation only.",
		ConnectH:       "Connect",
		EndpointL:      "MCP endpoint",
		ClaudeAI:       "claude.ai: Settings → Connectors → Add custom connector, paste the endpoint and sign in with Google.",
		ClaudeCode:     "Claude Code:",
		ClaudeCodeThen: "then run /mcp and sign in with Google.",
		Other:          "Other clients: any MCP client with Streamable HTTP and OAuth sign-in.",
		StepsLead:      "Do these in order. The connector refuses to sign you in until your access is approved.",
		AccessH:        "Request access",
		Access:         "Sign in with Google, record your consent and request access. Then wait until the request is approved.",
		LinkH:          "Link your Glovo account",
		Link:           "Follow the steps on the link page. You need a computer (macOS or Linux) with Go and Google Chrome, and a Glovo account that signs in with a password or an email code.",
		AddH:           "Add the connector",
		Add:            "Add the endpoint to your client and sign in with the same Google account.",
		CanH:           "What it can do",
		Can: []string{
			"Search stores, menus and products near your address.",
			"Read your order history and statistics.",
			"Suggest what to order and plan a reorder.",
			"Show what is in your Glovo basket.",
		},
		CanNote: "The connector does not change your basket. Add the items, place and pay for the order in the Glovo app.",
		NeverH:  "What it never does",
		Never: []string{
			"No basket changes, checkout, payment or order placement. Those tools are not offered, and calls to them are refused.",
			"The tools never read or return payment details.",
		},
		SafeH: "Security",
		Safe: []string{
			"Sign-in goes through MCTL (OAuth 2.1, api.mctl.ai); invited people sign in with their Google account. Every request is checked. Only invited accounts get in.",
			"The Glovo session is never sent to the AI client.",
			"Data processed: your order history, basket and addresses, to answer your requests. From time to time the service also refreshes the stored session and reads your basket to keep it working.",
			"Every tool call writes one audit line, without arguments or results.",
		},
		BtnConnect: "Connect",
		StatTools:  "tools available", StatNoPay: "checkout or payment tools",
		StatAuthL: "sign-in with MCTL or Google", StatAudit: "audit line per tool call",
		Footer: "Not affiliated with or endorsed by Glovo.",
		Locale: "en_US", ProductName: "Glovo MCP",
		SkipL: "Skip to content", LangNavL: "Language", FooterNavL: "Footer",
		PrivacyL: "Privacy", ContactL: "Contact",
	},
	"es": {
		Lang:           "es",
		Title:          "Glovo para tu asistente de IA",
		Lead:           "Conecta Claude o cualquier cliente MCP a tu cuenta de Glovo: busca tiendas y platos, revisa pedidos anteriores, consulta tu cesta, recibe sugerencias y planifica un pedido repetido. Cada persona invitada vincula su propia cuenta. La cesta la llenas tú, y el pedido lo haces y lo pagas tú, en la app de Glovo.",
		Preview:        "Vista previa privada: acceso solo por invitación.",
		ConnectH:       "Conectar",
		EndpointL:      "Endpoint MCP",
		ClaudeAI:       "claude.ai: Configuración → Conectores → Añadir conector personalizado, pega el endpoint e inicia sesión con Google.",
		ClaudeCode:     "Claude Code:",
		ClaudeCodeThen: "después ejecuta /mcp e inicia sesión con Google.",
		Other:          "Otros clientes: cualquier cliente MCP con Streamable HTTP e inicio de sesión OAuth.",
		StepsLead:      "Sigue estos pasos en orden. El conector no te deja iniciar sesión hasta que tu acceso esté aprobado.",
		AccessH:        "Solicita acceso",
		Access:         "Inicia sesión con Google, registra tu consentimiento y solicita acceso. Después espera a que se apruebe la solicitud.",
		LinkH:          "Vincula tu cuenta de Glovo",
		Link:           "Sigue los pasos de la página de vinculación. Necesitas un ordenador (macOS o Linux) con Go y Google Chrome, y una cuenta de Glovo en la que se entre con contraseña o con un código por correo.",
		AddH:           "Añade el conector",
		Add:            "Añade el endpoint a tu cliente e inicia sesión con la misma cuenta de Google.",
		CanH:           "Qué puede hacer",
		Can: []string{
			"Buscar tiendas, menús y productos cerca de tu dirección.",
			"Leer tu historial de pedidos y estadísticas.",
			"Sugerir qué pedir y planificar un pedido repetido.",
			"Mostrar lo que hay en tu cesta de Glovo.",
		},
		CanNote: "El conector no cambia tu cesta. Los productos los añades tú, y el pedido lo haces y lo pagas en la app de Glovo.",
		NeverH:  "Qué nunca hace",
		Never: []string{
			"Sin cambiar la cesta, sin tramitar ni realizar pedidos, sin pagar. Esas herramientas no se ofrecen y las llamadas a ellas se rechazan.",
			"Las herramientas nunca leen ni devuelven datos de pago.",
		},
		SafeH: "Seguridad",
		Safe: []string{
			"El inicio de sesión pasa por MCTL (OAuth 2.1, api.mctl.ai); las personas invitadas entran con su cuenta de Google. Cada solicitud se verifica. Solo entran cuentas invitadas.",
			"La sesión de Glovo nunca se envía al cliente de IA.",
			"Datos tratados: tu historial de pedidos, tu cesta y tus direcciones, para responder a tus solicitudes. De vez en cuando el servicio también renueva la sesión guardada y lee tu cesta para que siga funcionando.",
			"Cada llamada a una herramienta deja una línea de auditoría, sin argumentos ni resultados.",
		},
		BtnConnect: "Conectar",
		StatTools:  "herramientas disponibles", StatNoPay: "herramientas de pago o de tramitación",
		StatAuthL: "inicio de sesión con MCTL o Google", StatAudit: "línea de auditoría por llamada",
		Footer: "Sin relación con Glovo ni respaldo de Glovo.",
		Locale: "es_ES", ProductName: "Glovo MCP",
		SkipL: "Saltar al contenido", LangNavL: "Idioma", FooterNavL: "Pie de página",
		PrivacyL: "Privacidad", ContactL: "Contacto",
	},
	"ru": {
		Lang:           "ru",
		Title:          "Glovo для вашего AI-ассистента",
		Lead:           "Подключите Claude или любой MCP-клиент к вашему аккаунту Glovo: поиск магазинов и блюд, история заказов, просмотр корзины, подсказки и план повторного заказа. Каждый приглашённый подключает свой аккаунт. Корзину вы собираете, заказ оформляете и оплачиваете сами, в приложении Glovo.",
		Preview:        "Закрытый доступ: только по приглашению.",
		ConnectH:       "Подключение",
		EndpointL:      "MCP-адрес",
		ClaudeAI:       "claude.ai: Settings → Connectors → Add custom connector, вставьте адрес и войдите через Google.",
		ClaudeCode:     "Claude Code:",
		ClaudeCodeThen: "затем /mcp и вход через Google.",
		Other:          "Другие клиенты: любой MCP-клиент со Streamable HTTP и входом по OAuth.",
		StepsLead:      "Выполните шаги по порядку. Пока доступ не одобрен, войти в коннектор не получится.",
		AccessH:        "Запросите доступ",
		Access:         "Войдите через Google, запишите согласие и запросите доступ. Затем дождитесь одобрения заявки.",
		LinkH:          "Привяжите аккаунт Glovo",
		Link:           "Следуйте шагам на странице привязки. Нужны компьютер (macOS или Linux) с Go и Google Chrome и аккаунт Glovo со входом по паролю или коду из письма.",
		AddH:           "Добавьте коннектор",
		Add:            "Добавьте адрес в ваш клиент и войдите тем же аккаунтом Google.",
		CanH:           "Что умеет",
		Can: []string{
			"Искать магазины, меню и товары рядом с вашим адресом.",
			"Читать историю заказов и статистику.",
			"Подсказывать, что заказать, и подготовить повторный заказ.",
			"Показывать, что лежит в вашей корзине Glovo.",
		},
		CanNote: "Коннектор не меняет вашу корзину. Товары вы добавляете, заказ оформляете и оплачиваете сами, в приложении Glovo.",
		NeverH:  "Чего не делает никогда",
		Never: []string{
			"Не меняет корзину, не оформляет и не отправляет заказ, не платит. Таких инструментов нет, а вызовы к ним отклоняются.",
			"Инструменты никогда не читают и не возвращают платёжные данные.",
		},
		SafeH: "Безопасность",
		Safe: []string{
			"Вход идёт через MCTL (OAuth 2.1, api.mctl.ai); приглашённые входят своим аккаунтом Google. Каждый запрос проверяется. Пускают только приглашённые аккаунты.",
			"Сессия Glovo никогда не передаётся AI-клиенту.",
			"Обрабатываются история заказов, корзина и адреса, чтобы отвечать на ваши запросы. Время от времени сервис сам обновляет сохранённую сессию и читает корзину, чтобы она продолжала работать.",
			"Каждый вызов инструмента оставляет одну строку аудита, без аргументов и результатов.",
		},
		BtnConnect: "Подключить",
		StatTools:  "инструментов доступно", StatNoPay: "инструментов оформления или оплаты",
		StatAuthL: "вход через MCTL или Google", StatAudit: "строка аудита на вызов",
		Footer: "Не связан с Glovo и не одобрен Glovo.",
		Locale: "ru_RU", ProductName: "Glovo MCP",
		SkipL: "К содержимому", LangNavL: "Язык", FooterNavL: "Нижняя навигация",
		PrivacyL: "Конфиденциальность", ContactL: "Контакты",
	},
}

var landingTmpl = template.Must(template.New("landing").Funcs(template.FuncMap{"icon": landingIcon}).Parse(`<!doctype html>
<html lang="{{.T.Lang}}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.T.Title}}</title>
<meta name="description" content="{{.T.Lead}}">
<meta name="robots" content="noindex">
<meta name="color-scheme" content="dark light">
<meta name="theme-color" media="(prefers-color-scheme: dark)" content="` + landingThemeDark + `">
<meta name="theme-color" media="(prefers-color-scheme: light)" content="` + landingThemeLight + `">
<link rel="canonical" href="{{.SelfURL}}">
{{range .Langs}}<link rel="alternate" hreflang="{{.Code}}" href="{{.Alt}}">
{{end}}<link rel="alternate" hreflang="x-default" href="{{.Canonical}}">
<meta property="og:type" content="website">
<meta property="og:site_name" content="MCTL">
<meta property="og:title" content="{{.T.Title}}">
<meta property="og:description" content="{{.T.Lead}}">
<meta property="og:url" content="{{.SelfURL}}">
<meta property="og:locale" content="{{.T.Locale}}">
<meta name="twitter:card" content="summary">
<meta name="twitter:title" content="{{.T.Title}}">
<meta name="twitter:description" content="{{.T.Lead}}">
<style>{{.CSS}}</style>
</head>
<body>
<a class="skip-link" href="#main">{{.T.SkipL}}</a>
<header class="mctl-site-header mctl-site-header--app">
<div class="mctl-site-container mctl-site-header__inner">
<a class="mctl-site-brand" href="https://mctl.ai" aria-label="MCTL"><span class="mctl-site-brand__accent">M</span><span>CTL</span></a>
<span class="mctl-site-header__context">{{.T.ProductName}}</span>
<nav class="mctl-site-nav" aria-label="{{.T.LangNavL}}">{{range .Langs}}<a href="/?lang={{.Code}}" lang="{{.Code}}" hreflang="{{.Code}}" aria-label="{{.Name}} ({{.Label}})"{{if .Current}} aria-current="page"{{end}}>{{.Label}}</a>{{end}}</nav>
</div>
</header>
<main id="main">
<section class="lp-hero">
<div class="mctl-site-container lp-hero__inner">
<div class="lp-hero__text">
<span class="mctl-site-chip lp-eyebrow"><b>MCP</b><span>{{.T.Preview}}</span></span>
<h1 class="mctl-site-hero__title">{{.T.Title}}</h1>
<p class="mctl-site-hero__lede">{{.T.Lead}}</p>
<div class="lp-actions">
<a class="btn btn-primary" href="#connect">{{.T.BtnConnect}}</a>
<a class="btn btn-secondary" href="#can">{{.T.CanH}}</a>
</div>
</div>
<div class="lp-plate">
<p class="lp-plate__label">{{.T.EndpointL}}</p>
<code class="lp-url">{{.Endpoint}}</code>
<p class="lp-plate__tags"><span>Streamable HTTP</span><span>OAuth 2.1</span></p>
</div>
</div>
<div class="mctl-site-container">
<ul class="lp-stats">{{range .Stats}}<li class="lp-stat"><span class="lp-stat__v">{{.V}}</span><span class="lp-stat__l">{{.L}}</span></li>{{end}}</ul>
</div>
</section>
<div class="mctl-site-container lp-body">
<section class="lp-sec" id="can" aria-labelledby="can-h">
<h2 class="mctl-site-section__title" id="can-h">{{.T.CanH}}</h2>
<ul class="lp-grid lp-grid--4">{{range $i, $t := .T.Can}}<li class="lp-card">{{icon (index $.CanIcons $i)}}<p>{{$t}}</p></li>{{end}}</ul>
<p class="lp-note">{{icon "info"}}<span>{{.T.CanNote}}</span></p>
</section>
<section class="lp-sec" id="never" aria-labelledby="never-h">
<h2 class="mctl-site-section__title" id="never-h">{{.T.NeverH}}</h2>
<ul class="lp-grid lp-grid--2 lp-never">{{range $i, $t := .T.Never}}<li class="lp-card">{{icon (index $.NeverIcons $i)}}<p>{{$t}}</p></li>{{end}}</ul>
</section>
<section class="lp-sec" id="connect" aria-labelledby="connect-h">
<h2 class="mctl-site-section__title" id="connect-h">{{.T.ConnectH}}</h2>
<p class="lp-lead">{{.T.StepsLead}}</p>
<ol class="lp-steps">
<li class="lp-card"><div><h3>{{.T.AccessH}}</h3>
<p>{{.T.Access}}</p>
<p><a href="` + landingAccessURL + `">` + landingAccessURL + `</a></p></div></li>
<li class="lp-card"><div><h3>{{.T.LinkH}}</h3>
<p>{{.T.Link}}</p>
<p><a href="{{.LinkURL}}">{{.LinkURL}}</a></p></div></li>
<li class="lp-card"><div><h3>{{.T.AddH}}</h3>
<p>{{.T.Add}}</p>
<p class="lp-endpoint">{{.T.EndpointL}}: <code class="endpoint">{{.Endpoint}}</code></p>
<div class="lp-grid lp-grid--3">
<div class="lp-card">{{icon "plug"}}<div><p>{{.T.ClaudeAI}}</p></div></div>
<div class="lp-card">{{icon "terminal"}}<div><p>{{.T.ClaudeCode}}</p>
<pre tabindex="0"><code>claude mcp add --transport http glovo {{.Endpoint}}</code></pre>
<p>{{.T.ClaudeCodeThen}}</p></div></div>
<div class="lp-card">{{icon "grid"}}<div><p>{{.T.Other}}</p></div></div>
</div></div></li>
</ol>
</section>
<section class="lp-sec" id="security" aria-labelledby="security-h">
<h2 class="mctl-site-section__title" id="security-h">{{.T.SafeH}}</h2>
<ul class="lp-grid lp-grid--2">{{range $i, $t := .T.Safe}}<li class="lp-card">{{icon (index $.SafeIcons $i)}}<p>{{$t}}</p></li>{{end}}</ul>
</section>
</div>
</main>
<footer class="mctl-site-footer">
<div class="mctl-site-container mctl-site-footer__inner">
<nav class="mctl-site-footer__links" aria-label="{{.T.FooterNavL}}">
<a href="https://mctl.ai" rel="noopener">MCTL</a>
<a href="` + landingPrivacyURL + `" rel="noopener">{{.T.PrivacyL}}</a>
<a href="mailto:` + landingContactEmail + `">{{.T.ContactL}}</a>
</nav>
<p class="mctl-site-footer__copy">{{.T.Footer}}</p>
</div>
</footer>
</body>
</html>
`))

var landingCSP = func() string {
	sum := sha256.Sum256([]byte(landingCSS))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
		"'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
}()

type landingLang struct {
	Code, Label, Name, Alt string
	Current                bool
}

// Page-level constants. The theme colours are the page backgrounds:
// --mctl-surface-dark-bg of the pinned design version and --l-cream of
// landing.css (TestLandingThemeColorsMatchTokens keeps them in step); Privacy is the platform's page (trailing slash: the bare path
// redirects), Contact is the platform's public support address.
const (
	landingThemeDark    = "#0a0b0d"
	landingThemeLight   = "#fff8e6"
	landingPrivacyURL   = "https://mctl.ai/privacy/"
	landingContactEmail = "support@mctl.ai"
	// landingAccessURL is linkflow.AccessURL, the first onboarding step
	// (TestLandingOnboardingStepsInOrder keeps the two equal).
	landingAccessURL = "https://api.mctl.ai/glovo/access"
)

// landingLangNames are the languages' own names, for the accessible name of
// each language link.
var landingLangNames = map[string]string{"en": "English", "es": "Español", "ru": "Русский"}

// Canonical is per language: each variant names its own ?lang= URL, which the
// hreflang set also lists, and x-default is the bare URL. A bare-URL canonical
// on every variant would contradict the alternates.

// landingOrigin is the page's bare URL derived from the MCP endpoint
// ("https://host/mcp" -> "https://host/").
func landingOrigin(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "/"
	}
	return u.Scheme + "://" + u.Host + "/"
}

// pickLang chooses the page language: an explicit ?lang, then the cookie
// a previous ?lang set, then Accept-Language, else English. It reports
// whether the choice came from ?lang, so the caller can remember it.
func pickLang(r *http.Request) (lang string, explicit bool) {
	if q := strings.ToLower(r.URL.Query().Get("lang")); isLandingLang(q) {
		return q, true
	}
	if c, err := r.Cookie(langCookie); err == nil && isLandingLang(c.Value) {
		return c.Value, false
	}
	// Tags are taken in header order; a tag with q=0 is refused, other
	// weights are not ranked (browsers already send them in order).
	for _, part := range strings.Split(r.Header.Get("Accept-Language"), ",") {
		tag, params, _ := strings.Cut(part, ";")
		if q := strings.ReplaceAll(strings.TrimSpace(params), " ", ""); q == "q=0" || q == "q=0.0" || q == "q=0.00" || q == "q=0.000" {
			continue
		}
		base, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
		if isLandingLang(base) {
			return base, false
		}
	}
	return "en", false
}

func isLandingLang(s string) bool {
	for _, l := range landingLangs {
		if s == l {
			return true
		}
	}
	return false
}

// RenderLanding renders the page for lang (one of LandingLangs) with the
// given MCP endpoint. The Cloudflare Worker in landing-worker/ serves the
// same bytes, generated by cmd/landing-gen.
func RenderLanding(lang, endpoint string) ([]byte, error) {
	if !isLandingLang(lang) {
		lang = "en"
	}
	origin := landingOrigin(endpoint)
	langs := make([]landingLang, 0, len(landingLangs))
	for _, l := range landingLangs {
		langs = append(langs, landingLang{
			Code: l, Label: strings.ToUpper(l), Name: landingLangNames[l],
			Alt: origin + "?lang=" + l, Current: l == lang,
		})
	}
	var buf bytes.Buffer
	err := landingTmpl.Execute(&buf, struct {
		T                               landingText
		CSS                             template.CSS
		Endpoint                        string
		LinkURL                         string
		Canonical                       string
		SelfURL                         string
		Langs                           []landingLang
		Stats                           []landingStat
		CanIcons, NeverIcons, SafeIcons []string
	}{landingTexts[lang], template.CSS(landingCSS), endpoint, origin + "link", origin, origin + "?lang=" + lang, langs, //nolint:gosec // G203: landingCSS is a compile-time constant, never input
		landingStats(landingTexts[lang]), canIcons, neverIcons, safeIcons})
	return buf.Bytes(), err
}

// LandingCSP is the page's Content-Security-Policy.
func LandingCSP() string { return landingCSP }

// LandingLangs lists the page languages; the first is the default.
func LandingLangs() []string { return append([]string(nil), landingLangs...) }

// LandingLangCookie remembers an explicit ?lang choice.
const LandingLangCookie = langCookie

func (g *Gateway) handleLanding(w http.ResponseWriter, r *http.Request) {
	lang, explicit := pickLang(r)
	page, err := RenderLanding(lang, g.cfg.Resource)
	if err != nil {
		g.log.Warn("landing render failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if explicit {
		http.SetCookie(w, &http.Cookie{
			Name: langCookie, Value: lang, Path: "/", MaxAge: 365 * 24 * 3600,
			HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
		})
	}
	h := w.Header()
	h.Set("Content-Security-Policy", landingCSP)
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Language", lang)
	h.Set("Cache-Control", "private, max-age=300")
	h.Set("Vary", "Accept-Language, Cookie")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(page) //nolint:gosec // G705: page is html/template output; lang is one of landingLangs (pickLang validates it)
}
