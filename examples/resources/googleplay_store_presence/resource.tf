resource "googleplay_store_presence" "example" {
  package_name    = "com.example.app"
  contact_website = "https://example.com/support"

  listings = {
    "en-US" = {
      title             = "Example"
      short_description = "Keep track of your tasks."
    }
    "de-DE" = {
      short_description = "Behalte deine Aufgaben im Blick."
    }
  }
}
