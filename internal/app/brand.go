// Package app contains the product modules.
package app

import "github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"

// Brand is the product description used on every page.
var Brand = platform.Brand{
	Name: "Countersign", Tagline: "See the action before it is sent",
	Description: "Countersign is a self-hosted desk for a team's actions in its own systems. Type a short command, read the exact request, say yes. With second approvals, standing limits, chains, undo and a complete log.",
	Repo:        "https://github.com/imranbru99/slashy-ai-alternative-source-code",
	Features: []platform.Feature{
		{Icon: "bolt", Title: "Short commands", Text: "Write /invoice client=Osei amount=120 and get help with every word while you type. Choices come from the other system. Who does not like typing opens the same command as a form."},
		{Icon: "file", Title: "The whole request on one slip", Text: "Address, values and body stand on the slip before anything leaves. The bytes you agreed to are the bytes that are sent. If the command or the connection changes in the meantime, the slip becomes invalid."},
		{Icon: "users", Title: "Two people for risky things", Text: "A command marked as risky needs a yes from two different people. The second one has to be a manager or an owner."},
		{Icon: "check", Title: "Approvals in advance, with limits", Text: "Let small things through without a question: up to an amount, a number of times a day, for one client, until a date. Limits hold when many requests come at the same moment."},
		{Icon: "plug", Title: "Your systems, from their own description", Text: "Read an OpenAPI 3 file in JSON or YAML, or describe a request by hand. A manager picks the few operations that people need and gives them good names."},
		{Icon: "layers", Title: "Chains", Text: "Place an order, then write the invoice with its total. Results flow from step to step, and each change waits for a yes of its own."},
		{Icon: "shield", Title: "Secrets stay put", Text: "Secrets are stored encrypted, go only to the address they were saved for, never follow a redirect and never appear in a page, the log, an export or a question to a model."},
		{Icon: "list", Title: "A log that answers questions", Text: "Who asked, who agreed, what was sent, what came back and how long it took. Marked values are left out. Take an action back where the other system offers an opposite."},
		{Icon: "clock", Title: "Schedules and events", Text: "Start a command every morning, or when the web shop reports an order. What arrives by itself waits for a yes like everything else."},
		{Icon: "chat", Title: "A sentence, if you like", Text: "With a language model connected, a sentence is turned into a filled form. The model cannot send, sees no secrets and gets no answers of your systems."},
	},
	FAQ: []platform.QA{
		{Q: "Which services does it connect to?", A: "To systems with an HTTP interface that you can describe with an OpenAPI 3 file or by hand. There are no ready connections to named services in the box, and none was tested against a real one. What was tested is the built-in practice system and test servers made for the purpose."},
		{Q: "Do I need a language model?", A: "No. Commands, forms, chains, approvals, schedules, events and the log work without one. Only the field for a whole sentence needs a model, and it says so when none is connected."},
		{Q: "Can the model do something on its own?", A: "No. It gets your sentence and the list of commands and returns a suggestion. That suggestion fills a form, and you go on from there."},
		{Q: "What happens when the connection breaks after sending?", A: "The slip says that the outcome is unknown and asks a person to look in the other system. Nothing is sent again by itself. Where the other system supports a sending key, you can choose to send once more with the same key."},
		{Q: "Can two people press yes at the same time?", A: "Yes, and the request is still sent once. The first yes moves the slip on in a single step in the database, and the second one is told that it was sent already."},
		{Q: "What if an answer of another system contains instructions?", A: "It stays text. Answers are shown as tables, cards or plain text. A chain may put a single value of an answer into a field of the next step, where it is checked like any typed value."},
		{Q: "Which ways of signing in are supported?", A: "A bearer token, a key in a header, user name and password, and OAuth 2 with client credentials. Sign-in in the name of a single person, as in the authorization code flow, is not supported."},
		{Q: "Is Countersign the same as Slashy?", A: "No. It is an independent project with its own code and has no connection to Slashy."},
	},
	Plans: []platform.Plan{
		{Key: "free", Name: "Pad", Blurb: "For trying it out in a small team.", Limits: map[string]int64{"connections": 2, "commands": 25, "sends": 100, "sentences": 30, "seats": 3}, Perks: []string{"2 connections, 25 commands", "100 changes sent a month", "3 seats", "Reading is not counted"}},
		{Key: "block", Name: "Block", Blurb: "For a team that works in several systems.", Price: 1900, Limits: map[string]int64{"connections": 12, "commands": 250, "sends": 5000, "sentences": 2000, "seats": 20}, Perks: []string{"12 connections, 250 commands", "5,000 changes sent a month", "2,000 sentences for the model", "20 seats"}},
		{Key: "ledger", Name: "Ledger", Blurb: "For companies with many teams.", Price: 9900, Limits: map[string]int64{"connections": -1, "commands": -1, "sends": -1, "sentences": -1, "seats": -1}, Perks: []string{"Unlimited connections and commands", "Unlimited changes", "Unlimited sentences", "Unlimited seats"}},
	},
	Nav: []platform.NavItem{
		{Href: "/app/log", Label: "Log", Icon: "list", Min: "viewer"}, {Href: "/app/chains", Label: "Chains", Icon: "layers", Min: "viewer"}, {Href: "/app/standing", Label: "Standing approvals", Icon: "check", Min: "editor"}, {Href: "/app/schedules", Label: "Schedules", Icon: "clock", Min: "viewer"}, {Href: "/app/incoming", Label: "Incoming events", Icon: "mail", Min: "editor"}, {Href: "/app/connections", Label: "Connections", Icon: "plug", Min: "viewer"}, {Href: "/app/runbooks", Label: "Runbooks", Icon: "book", Min: "viewer"}, {Href: "/app/notices", Label: "Notices", Icon: "bell", Min: "viewer"}, {Href: "/app/practice", Label: "Practice system", Icon: "play", Min: "viewer"},
	},
	Metrics:   map[string]string{"sends": "changes sent", "sentences": "sentences for the model"},
	About:     []string{"In most teams, a small action in another system means a tab, a login, a search and a form with thirty fields. Scripts make that quick, and nobody can tell afterwards what they did.", "Countersign puts a slip between the wish and the deed. It is quick to write, everybody can read it, and it stays in the block when the deed is done."},
	DocsIntro: "Read from your systems and write slips with a workspace key. Send signed events. Manage runbooks and notices.",
}
