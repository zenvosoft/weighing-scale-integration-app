// Command weighing-scale-integration-app saves weights from scales directly
// to production records.
package main

import (
	"log"

	"zenvosoft.com/weighing-scale-integration-app/internal/domain"
	"zenvosoft.com/weighing-scale-integration-app/internal/handlers"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/auth"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/web"
	"zenvosoft.com/weighing-scale-integration-app/ui"
)

func main() {
	app, err := web.New(web.Config{
		Name:      "Weighing Scale Integration",
		Tagline:   "Save weights directly to production records",
		Accent:    "#3f6212",
		Port:      8041,
		RoleNames: map[string]string{auth.Operator: "Weighing operator", auth.Supervisor: "Production lead"},
		Nav: []web.NavItem{
			{Label: "Dashboard", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Orders", Path: "/orders", Role: auth.Viewer},
			{Label: "Weights", Path: "/weights", Role: auth.Viewer},
			{Label: "Scales", Path: "/scales", Role: auth.Viewer},
			{Label: "Recipes", Path: "/recipes", Role: auth.Viewer},
			{Label: "Materials", Path: "/materials", Role: auth.Viewer},
			{Label: "Containers", Path: "/containers", Role: auth.Viewer},
			{Label: "Reports", Path: "/reports", Role: auth.Viewer},
			{Label: "Practice scale", Path: "/practice", Role: auth.Viewer},
			{Label: "Settings", Path: "/settings", Role: auth.Supervisor},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		log.Fatal(err)
	}
	svc := domain.New(app.DB, app.Audit)
	handlers.Register(app, svc)
	app.OnStart(svc.Start)
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
