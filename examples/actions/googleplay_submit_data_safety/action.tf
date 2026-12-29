action "googleplay_submit_data_safety" "app" {
  config {
    package_name  = "com.example.app"
    safety_labels = file("${path.module}/reviewed-data-safety.csv")
  }
}
